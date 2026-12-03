"""Manage isolated Agent service profiles and actor tokens for the demo."""

import hashlib
import os
import re
import subprocess
import tempfile
from pathlib import Path

from demo_state import inventory, owned_resources, plain_path
from ops import ROOT, OperationError, build_agent_image, mcp_url, run

TOKEN_DIDS = {"a1": "did:web:a.local:a1", "b1": "did:web:b.local:b1", "b2": "did:web:b.local:b2"}
SERVICES = (*TOKEN_DIDS, "assistant")


def prepare_profiles(config, output):
    config = plain_path(config)
    if not config.exists():
        return None
    if not config.is_file():
        raise OperationError(f"Agent configuration is not a regular file: {config}")
    try:
        run(["go", "run", "grad/agent/cmd/grad-agent", "doctor", "--config", config,
             "--prepare-service-configs", output, "--mcp-a1", mcp_url("a"),
             "--mcp-b1", mcp_url("b"), "--mcp-c", mcp_url("c")],
            cwd=ROOT, stdout=subprocess.DEVNULL)
    except subprocess.CalledProcessError:
        raise OperationError(f"invalid Agent configuration or key source in {config}") from None
    return output


def agent_project(fabric_project):
    return f"{fabric_project}-agent"


def remove_resources(objects, *, clean=False, runner=None):
    runner = runner or run
    for obj in objects:
        if obj.kind == "container":
            if obj.state == "running":
                runner(["docker", "stop", obj.name])
            runner(["docker", "container", "rm", *(["-v"] if clean else []), obj.name])
    for obj in objects:
        if obj.kind == "network" or (clean and obj.kind == "volume"):
            runner(["docker", obj.kind, "rm", obj.name])


def agent_source_digest():
    """Identify the Docker build inputs, including local source edits."""
    inputs = [ROOT / "infra/demo/agent.Dockerfile", ROOT / "infra/demo/agent.Dockerfile.dockerignore"]
    inputs.extend(path for path in (ROOT / "agent").rglob("*") if path.is_file()
                  and ".local" not in path.relative_to(ROOT).parts
                  and path.name != ".DS_Store" and path.suffix != ".env")
    digest = hashlib.sha256()
    for path in sorted(inputs):
        digest.update(path.relative_to(ROOT).as_posix().encode())
        digest.update(b"\0")
        digest.update(hashlib.sha256(path.read_bytes()).digest())
    return digest.hexdigest()


class AgentService:
    def __init__(self, store, state, workbench):
        self.store = store
        self.state = state
        self.workbench = workbench

    def reconcile(self, staged):
        project = agent_project(self.state["project"])
        owned = owned_resources(self.state, inventory())
        if staged is None:
            members = [item for item in owned if item.project == project]
            remove_resources(members)
            mounts = plain_path(self.store.agent_mounts)
            for role in SERVICES:
                profile = plain_path(mounts / role)
                if profile.is_dir():
                    for name in ("agent.yaml", "model-key", "mcp-token"):
                        plain_path(profile / name).unlink(missing_ok=True)
                    if not any(profile.iterdir()):
                        profile.rmdir()
            if mounts.is_dir() and not any(mounts.iterdir()):
                mounts.rmdir()
            if self.state.pop("agentRevisions", None) is not None:
                self.store.save(self.state)
            return False
        source_digest = agent_source_digest()
        previous_image = self.state.get("agentImage")
        image = previous_image
        revisions = self.state.get("agentRevisions", {})
        if not image or source_digest != self.state.get("agentSourceDigest"):
            image = build_agent_image()
        if not re.fullmatch(r"sha256:[a-f0-9]{64}", image):
            raise OperationError("invalid recorded Agent image")
        run(["docker", "image", "inspect", "--format", "{{.Id}}", image], capture=True)

        plain_path(self.store.agent_mounts).mkdir(mode=0o700, exist_ok=True)
        prepared = {}
        changed = []
        for role in SERVICES:
            dest = plain_path(self.store.agent_mounts / role)
            dest.mkdir(mode=0o700, exist_ok=True)
            fingerprint = hashlib.sha256()
            for name in ("agent.yaml", "model-key"):
                path = staged / role / name
                fingerprint.update(hashlib.sha256(plain_path(path).read_bytes()).digest())
                publish_private(path, dest / name)
            issued = False
            if role in TOKEN_DIDS:
                token = plain_path(dest / "mcp-token")
                if not token.is_file():
                    staged_token = staged / role / "mcp-token"
                    self.issue_token(role, staged_token)
                    publish_private(staged_token, token)
                    issued = True
                # A failed restart leaves the mounted token ahead of the saved revision.
                fingerprint.update(hashlib.sha256(token.read_bytes()).digest())
            prepared[role] = fingerprint.hexdigest()
            if issued or image != previous_image or revisions.get(role) != prepared[role]:
                changed.append(role)

        env = {
            "DEMO_AGENT_IMAGE": image,
            "DEMO_AGENT_CONFIG_DIR": str(self.store.agent_mounts),
            "DEMO_FABRIC_PROJECT": self.state["project"],
            "GRAD_DEMO_OWNER": self.state["owner"],
            "WORKBENCH_UID": str(os.getuid()),
            "WORKBENCH_GID": str(os.getgid()),
        }
        compose = ["docker", "compose", "-p", project, "-f", ROOT / "infra/demo/agent.compose.yaml"]
        # Recreate only affected Agent processes. Domain containers always
        # use the same assistant address, regardless of whether it resolves.
        if changed:
            run([*compose, "up", "-d", "--force-recreate", "--wait", "--wait-timeout", "20", *changed], env=env)
        run([*compose, "up", "-d", "--wait", "--wait-timeout", "20"], env=env)
        self.store.save(self.state, agentImage=image, agentSourceDigest=source_digest, agentRevisions=prepared)
        return True

    def issue_token(self, role, dest):
        remote = "/tmp/grad-demo-mcp-token"
        domain = role[0]
        try:
            self.workbench.compose(domain, "exec", "-T", "backend", "procurement-node", "issue-actor-token",
                                   "--config", "/run/workbench/config.json", "--subject", TOKEN_DIDS[role],
                                   "--out", remote, stdout=subprocess.DEVNULL)
            # Docker's archive copy cannot read the backend's private tmpfs.
            # Capture the token directly in a pipe and keep it out of logs.
            value = self.workbench.compose(domain, "exec", "-T", "backend", "cat", remote,
                                           capture=True, timeout=10).strip()
            if not re.fullmatch(r"mcp_[A-Za-z0-9_-]{43}", value):
                raise OperationError(f"{role.upper()} did not produce an MCP token")
            fd = os.open(dest, os.O_WRONLY | os.O_CREAT | os.O_EXCL | os.O_NOFOLLOW, 0o600)
            with os.fdopen(fd, "w") as out:
                out.write(value)
        finally:
            try:
                self.workbench.compose(domain, "exec", "-T", "backend", "rm", "-f", remote, stdout=subprocess.DEVNULL)
            except subprocess.CalledProcessError:
                # The private container tmpfs disappears on a restart.
                pass


def publish_private(source, dest):
    contents = plain_path(source).read_bytes()
    dest = plain_path(dest)
    if dest.is_file() and dest.read_bytes() == contents:
        dest.chmod(0o600)
        return
    with tempfile.NamedTemporaryFile(dir=dest.parent, delete=False) as tmp:
        tmp.write(contents)
        tmp.flush()
        temp_name = Path(tmp.name)
    try:
        temp_name.replace(dest)
    finally:
        temp_name.unlink(missing_ok=True)

