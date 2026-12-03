"""Manage the repository's local three-domain procurement demo."""

import argparse
import hashlib
import json
import re
import shlex
import shutil
import subprocess
import sys
import tempfile
import time
from datetime import datetime, timezone
from pathlib import Path

from agent_service import AgentService, SERVICES, agent_project, prepare_profiles, remove_resources
from demo_state import FABRIC_PORT, DemoState, docker_engine, inventory, owned_resources, plain_path, preflight, projects
from ops import ACCOUNTS, PORTS, ROOT, TAGS, OperationError, Workbench, build_images, network_project, run

REBUILD = "mise run demo:clean && mise run demo:up"


def utc(timestamp):
    return datetime.fromtimestamp(timestamp, timezone.utc).isoformat(timespec="seconds")


def check_expiry(expires):
    if expires and time.time() >= expires:
        raise OperationError(f"demo fixtures expired at {utc(expires)}. To rebuild: {REBUILD}")


def read_record(path):
    return json.loads(plain_path(path).read_text())


def material_digest(mounts, deployment):
    """Bind private domain mounts without browser trust exports or Agent inputs."""
    digest = hashlib.sha256()

    def bind_file(path):
        digest.update(path.relative_to(mounts).as_posix().encode() + b"\0")
        with path.open("rb") as stream:
            digest.update(hashlib.file_digest(stream, "sha256").digest())

    auditor_enrolled = False
    for domain, (_, password) in ACCOUNTS.items():
        mount = plain_path(mounts / domain)
        config = read_record(mount / "config.json")
        if config["domainId"] != domain.upper() or config["deploymentId"] != deployment:
            raise OperationError(f"{domain.upper()} private mount belongs to another deployment")
        if domain == "c":
            auditor_enrolled = bool(config.get("auditorFingerprint"))
        for name in ("admin-password", password, "postgres-password", "internal-ca.crt", "internal.crt", "internal.key"):
            if not plain_path(mount / name).is_file():
                raise OperationError(f"{domain.upper()} missing private material: {name}")
        for path in sorted(mount.rglob("*")):
            if plain_path(path).is_dir() or path.name in {"browser-root.crt", "llm.env", "model-api-key", "agent.yaml"}:
                continue
            bind_file(path)
    if auditor_enrolled:
        for name in ("internal-ca.crt", "internal.crt", "internal.key"):
            path = plain_path(mounts / "auditor" / name)
            if not path.is_file():
                raise OperationError(f"auditor missing private material: {name}")
            bind_file(path)
    return digest.hexdigest()


class Demo:
    def __init__(self, store, state):
        self.store = store
        self.state = state

    def stage(self, name):
        self.store.save(self.state, stage=name, lastError="")
        print(name, file=sys.stderr, flush=True)

    def fabric(self, *args, **kwargs):
        env = {"FABRIC_INSTANCE": str(self.store.fabric), "FABRIC_PORT": str(FABRIC_PORT),
               "GRAD_DEMO_OWNER": self.state["owner"]}
        return run(["sh", ROOT / "infra/fabric/network.sh", *args], env=env, **kwargs)

    def ledger(self, action):
        component, options = "grad/framework/cmd/fwctl", []
        if action == "deploy":
            options = ["--manifest", ROOT / "infra/demo/deployment.json"]
        elif action == "seed":
            component = "grad/procurement/cmd/procurement-node"
        run(["go", "run", component, action, "--dir", self.store.fabric, *options],
            cwd=ROOT, env={"GRAD_DEMO_OWNER": self.state["owner"]}, stdout=subprocess.DEVNULL)

    def binding(self):
        return Workbench(self.state["project"], self.store.mounts, self.state["images"], self.state["owner"])

    def bind_volumes(self, project):
        bindings = self.state.get("volumes", {})
        if project in bindings:
            return
        names = sorted(r.name for r in owned_resources(self.state, inventory()) if r.project == project and r.kind == "volume")
        if not names:
            raise OperationError(f"missing persistent volumes for {project}")
        self.store.save(self.state, volumes=bindings | {project: names})

    def check_fixture(self):
        path = self.store.fabric / "registry/fixtures.json"
        if not path.exists():
            if self.state["expiresAt"]:
                raise OperationError(f"recorded fixtures are missing. To rebuild: {REBUILD}")
            return
        fixture = read_record(path)
        if fixture["deploymentId"] != self.state["deploymentId"]:
            raise OperationError("fixture deployment differs from demo deployment")
        expiry = min(int(v["exp"]) for v in fixture["credentials"].values())
        if self.state["expiresAt"] and self.state["expiresAt"] != expiry:
            raise OperationError("fixture expiry differs from instance record")
        check_expiry(expiry)
        self.store.save(self.state, expiresAt=expiry)

    def prepare_mounts(self):
        store, state = self.store, self.state
        pending = plain_path(store.root / ".prepare")
        if not state["materials"]:
            if store.mounts.exists():
                raise OperationError("published workbench mounts have no recorded identity")
            if pending.exists():
                shutil.rmtree(pending)
            run(["go", "run", "grad/procurement/cmd/procurement-node", "prepare",
                 "--fabric", store.fabric, "--output", pending], cwd=ROOT)
            store.save(state, materials=material_digest(pending, state["deploymentId"]))
        location = store.mounts if store.mounts.exists() else pending
        if material_digest(location, state["deploymentId"]) != state["materials"]:
            raise OperationError(f"prepared mount digest differs from the demo record. To rebuild: {REBUILD}")
        if location == pending:
            pending.rename(store.mounts)

    def up(self, staged_agent=None):
        store, state = self.store, self.state
        registry = plain_path(store.fabric / "registry")
        if state["stage"].startswith("clean"):
            raise OperationError("cleanup is incomplete. Resume with mise run demo:clean")
        check_expiry(state["expiresAt"])
        self.stage("fabric init")
        if not (store.fabric / "network.env").is_file():
            if store.fabric.exists() or state["project"]:
                raise OperationError(f"incomplete Fabric initialization. To rebuild: {REBUILD}")
            self.fabric("init")
        project = network_project(store.fabric)
        if state["project"] and project != state["project"]:
            raise OperationError("Fabric project differs from the instance record")
        store.save(state, project=project, networkDigest=hashlib.sha256((store.fabric / "network.env").read_bytes()).hexdigest())
        # Check the generated namespace before any command may create Docker objects in it.
        owned_resources(state, inventory())
        deployment = registry / "deployment.json"
        if state["deploymentId"] and (not deployment.is_file() or read_record(deployment)["deploymentId"] != state["deploymentId"]):
            raise OperationError(f"Fabric deployment differs from the instance record. To rebuild: {REBUILD}")
        if state["deploymentId"]:
            self.check_fixture()
        self.stage("fabric up")
        self.fabric("up")
        self.stage("ledger deploy")
        if not deployment.exists():
            self.ledger("deploy")
        identity = read_record(deployment)["deploymentId"]
        if not re.fullmatch(r"[a-f0-9]{64}", identity):
            raise OperationError("invalid Fabric deployment identifier")
        store.save(state, deploymentId=identity)
        self.check_fixture()
        self.stage("ledger seed")
        seed = registry / "seed.json"
        if not seed.exists():
            self.ledger("seed")
        report = read_record(seed)
        if (report["deploymentId"] != identity or not report["operations"] or
                any(op["status"] != "CONFIRMED" or op["commit"]["validationCode"] != "VALID" for op in report["operations"])):
            raise OperationError(f"incomplete or mismatched seed commits. To rebuild: {REBUILD}")
        self.check_fixture()
        self.stage("ledger check")
        self.ledger("check")
        self.bind_volumes(project)
        self.stage("workbench prepare")
        self.prepare_mounts()
        self.stage("workbench images")
        if not state["images"]:
            store.save(state, images=build_images())
        for side in TAGS:
            image = state["images"][side]
            if not re.fullmatch(r"sha256:[a-f0-9]{64}", image):
                raise OperationError(f"invalid recorded {side} image")
            run(["docker", "image", "inspect", "--format", "{{.Id}}", image], capture=True)
        wb = self.binding()
        for domain in PORTS:
            self.stage(f"{domain.upper()} compose up")
            wb.compose(domain, "up", "-d", "--wait", "--wait-timeout", "180")
            self.stage(f"{domain.upper()} HTTPS ready")
            wb.wait_ready(domain)
            self.bind_volumes(f"{project}-workbench-{domain}")
        attached = self.update_agent(staged_agent)
        print_access(store, state, attached)

    def update_agent(self, staged_agent):
        if staged_agent is not None:
            check_expiry(self.state["expiresAt"])
        self.stage("agent services" if staged_agent is not None else "agent optional")
        attached = AgentService(self.store, self.state, self.binding()).reconcile(staged_agent)
        self.stage("ready")
        return attached

    def stop(self, clean):
        store, state = self.store, self.state
        if clean:
            store.check_tree(state)
        objects = owned_resources(state, inventory()) if state["project"] else []
        action = "clean" if clean else "down"
        for project in projects(state["project"]):
            members = [obj for obj in objects if obj.project == project]
            if not members:
                continue
            self.stage(f"{action} {project}")
            # Stop consumers before Fabric. Address the owned domain containers directly
            # so a missing model input or an incomplete mount cannot prevent shutdown.
            if project == state["project"] and (store.fabric / "network.env").is_file():
                self.fabric("down")
                members = [r for r in owned_resources(state, inventory()) if r.project == project]
            remove_resources(members, clean=clean, runner=run)
        if state["project"]:
            remaining = [r.name for r in owned_resources(state, inventory()) if clean or r.kind != "volume"]
            if remaining:
                raise OperationError("remaining demo resources: " + ", ".join(remaining))
        if clean:
            self.stage("clean files")
            store.remove_files(state)
            print("Demo cleaned")
        else:
            self.stage("stopped")
            print("Demo stopped")


def print_access(store, state, attached):
    print(f"Deployment {state['deploymentId']}, fixtures expire {utc(state['expiresAt'])}")
    for domain, (account, password) in ACCOUNTS.items():
        mount = store.mounts / domain
        print(f"https://{domain}.localhost:{PORTS[domain]}  account {account}  password file {mount / password}")
        print(f"Trust the public CA in your demo browser: {mount / 'browser-root.crt'}")
    if attached:
        print("Independent Agent workers and workbench assistant are enabled.")
    else:
        print("Manual workbench is ready. Configure .local/agent.yaml or connect an external MCP client. See docs/AGENT.md.")


def status(demo, objects):
    state = demo.state
    print(f"Last stage: {state['stage']}")
    if state.get("lastError"):
        print(state["lastError"])
    if state["expiresAt"]:
        label = "expired" if time.time() >= state["expiresAt"] else "expire"
        print(f"Fixtures {label}: {utc(state['expiresAt'])}")
    if state["deploymentId"]:
        print(f"Deployment: {state['deploymentId']}")
    running = [r for r in objects if r.state == "running"]
    fabric = [r for r in running if r.project == state["project"]]
    print(f"Fabric: {len(fabric)} running containers")
    ready = []
    for domain in PORTS:
        project = f"{state['project']}-workbench-{domain}"
        services = {r.service for r in running if r.project == project}
        detail = "running: " + ", ".join(sorted(services)) if services else "stopped or not started"
        if "frontend" in services:
            try:
                demo.binding().ready(domain)
                ready.append(domain)
                detail = "ready"
            except (OperationError, OSError, ValueError, subprocess.SubprocessError) as err:
                detail = f"HTTPS check failed: {err}"
        print(f"{domain.upper()} https://{domain}.localhost:{PORTS[domain]} {detail}")
    agent_states = {r.service: r.health if r.state == "running" and r.health != "none" else r.state
                    for r in objects if r.kind == "container" and r.project == agent_project(state["project"])}
    agents = [f"{role} {agent_states.get(role) or 'missing'}" for role in SERVICES]
    agent_configured = demo.store.agent_config.exists()
    print("Agent: " + (", ".join(agents) if agent_states or agent_configured else "not mounted"))
    agents_ready = all(agent_states.get(role) == "healthy" for role in SERVICES)
    if fabric and len(ready) == len(PORTS) and (not agent_configured or agents_ready):
        return "ready"
    if not running and state["stage"] == "stopped":
        return "stopped"
    return "partial"


def redact_logs(output, store):
    # Logs may contain multiple PEM lines or echo an unlabelled configured credential.
    output = re.sub(r"-----BEGIN [^-]*PRIVATE KEY-----.*?(?:-----END [^-]*PRIVATE KEY-----|\Z)",
                    "[redacted private key]", output, flags=re.S)
    private_paths = [store.mounts / domain / name for domain in PORTS
                     for name in ("admin-password", "buyer-password", "auditor-password", "postgres-password")]
    private_paths.extend(store.agent_mounts / role / name for role in SERVICES
                         for name in ("model-key", "mcp-token"))
    for path in private_paths:
        if path.is_file() and (value := path.read_text().strip()):
            output = output.replace(value, "[redacted]")
    output = re.sub(r"mcp_[A-Za-z0-9_-]{43}", "[redacted]", output)
    output = re.sub(r"eyJ[A-Za-z0-9_-]+\.[A-Za-z0-9_-]+\.[A-Za-z0-9_-]+(?:~[A-Za-z0-9_.-]*)*",
                    "[redacted compact token]", output)
    output = re.sub(r"~[A-Za-z0-9_-]{10,}(?=~|\W|$)", "[redacted disclosure]", output)
    password = store.fabric / "view-password"
    if password.is_file() and (value := password.read_text().strip()):
        output = output.replace(value, "[redacted]")
    sensitive = re.compile(r"authorization[\"' :\t]|set-cookie|api[_-]?key|password|bearer\s|session[_-]?token", re.I)
    return "\n".join("[redacted log line]" if sensitive.search(line) else line for line in output.splitlines())


def logs(demo, objects, target, service, tail):
    project = demo.state["project"]
    if target is None:
        selected = projects(project)
    else:
        selected = [{"fabric": project, "agent": agent_project(project)}.get(target, f"{project}-workbench-{target}")]
    containers = [r for r in objects if r.kind == "container" and r.project in selected and
                  (service is None or r.service == service)]
    print(f"Last stage: {demo.state['stage']}")
    if demo.state.get("lastError"):
        print(demo.state["lastError"])
    if not containers:
        print("No matching containers")
    for container in containers:
        print(container.name)
        raw = run(["docker", "logs", "--tail", str(tail), container.name], capture=True, stderr=subprocess.STDOUT)
        print(redact_logs(raw, demo.store))


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    commands = parser.add_subparsers(dest="action", required=True)
    for action in ("up", "agent", "down", "clean", "status"):
        commands.add_parser(action)
    query = commands.add_parser("logs")
    query.add_argument("target", choices=[*PORTS, "fabric", "agent"], nargs="?")
    query.add_argument("service", nargs="?")
    query.add_argument("--tail", type=int, default=60)
    args = parser.parse_args()
    store = DemoState(ROOT)
    if args.action in ("status", "logs"):
        if plain_path(store.removal).exists():
            print("Local cleanup in progress. Resume with mise run demo:clean")
            return
        state = store.load()
        if state is None:
            print("Demo not created")
            return
        demo = Demo(store, state)
        if state.get("engine"):
            docker_engine(state["engine"])
        objects = owned_resources(state, inventory()) if state["project"] else []
        if args.action == "status":
            print("Demo " + status(demo, objects))
        else:
            logs(demo, objects, args.target, args.service, args.tail)
        return
    with store.lock():
        if plain_path(store.removal).exists():
            if args.action != "clean":
                raise OperationError("local cleanup incomplete. Resume with mise run demo:clean")
            store.finish_removal()
            print("Demo cleaned")
            return
        state = store.load()
        if args.action == "up":
            engine = preflight(store, state)
        elif state is None:
            print("Demo not created")
            return
        elif args.action == "agent" and state["stage"] not in {"ready", "agent services", "agent optional"}:
            raise OperationError("start the three-domain workbench with mise run demo:up first")
        elif args.action == "down" and state["stage"].startswith("clean"):
            raise OperationError("cleanup is incomplete. Resume with mise run demo:clean")
        elif state.get("engine"):
            docker_engine(state["engine"])
        demo = Demo(store, state)
        try:
            if args.action in {"up", "agent"}:
                with tempfile.TemporaryDirectory(dir=store.local) as tmp:
                    staged = prepare_profiles(store.agent_config, Path(tmp))
                    if args.action == "up":
                        if state is None:
                            state = store.create(engine)
                            demo.state = state
                        demo.up(staged)
                    else:
                        print("Agent enabled" if demo.update_agent(staged) else "Agent not mounted")
            else:
                demo.stop(clean=args.action == "clean")
        except (OSError, ValueError, KeyError, OperationError, subprocess.CalledProcessError) as err:
            reason = str(err)
            if isinstance(err, subprocess.CalledProcessError):
                reason = f"{shlex.join(map(str, err.cmd))} exited with code {err.returncode}"
            detail = f"{demo.state['stage'] if demo.state else 'preflight'}: {reason}"
            if state is not None and store.record.is_file() and not store.removal.exists():
                # Only persist errors from the fixed orchestration commands, never service logs.
                store.save(state, lastError=detail)
            raise OperationError(detail) from None


if __name__ == "__main__":
    try:
        main()
    except (OSError, ValueError, KeyError, OperationError, subprocess.CalledProcessError) as err:
        sys.exit(str(err))
