"""Enforce module dependencies and source boundaries from the Go workspace root."""

import argparse
from collections.abc import Iterator
import json
from pathlib import Path
import re
import subprocess

ROOT = Path(__file__).resolve().parent.parent
BUILD_TAGS = "db,fabriclive"
MODULES = {
    "protocol": "protocol",
    "chaincode": "chaincode",
    "framework": "framework",
    "procurement": "apps/procurement",
    "agent": "agent",
    "experiments": "experiments",
}
MODULE_EDGES = {
    "protocol": set(),
    "chaincode": {"protocol"},
    "framework": {"protocol"},
    "procurement": {"framework", "protocol"},
    "agent": set(),
    "experiments": {"agent", "framework", "procurement", "protocol"},
}
CORE = {"protocol", "chaincode", "framework"}
LLM = (
    "github.com/openai/openai-go",
    "github.com/anthropics/anthropic-sdk-go",
)
MCP = "github.com/modelcontextprotocol/go-sdk"
DRIVERS = (
    "database/sql",
    "net/http",
    "github.com/jackc/pgx",
    "github.com/hyperledger/fabric-gateway",
    "github.com/hyperledger/fabric-protos-go-apiv2",
    "google.golang.org/grpc",
)
FRAMEWORK_DOMAIN = {"ledger", "identity", "delegation", "policy", "gateway", "wallet"}
PROCUREMENT_TERMS = re.compile(
    r"procurement|purchas(?:e|er|ing)|supplier|buyer|"
    r"quote[._]read|order[._]create|quote_?(?:id|payload|scope|expired|outcome)|"
    r"order_?(?:id|payload|outcome)|product_?id|amount_?(?:minor|mismatch|limit)|"
    r'\b(?:RP|BM)\b|\b(?:quotes|orders)\b',
    re.IGNORECASE,
)
# Go imports can use raw or interpreted strings, with aliases and grouped declarations.
GO_TOKEN = re.compile(r'//[^\n]*|/\*[\s\S]*?\*/|"(?:[^"\\]|\\.)*"|`[^`]*`|\'(?:[^\'\\]|\\.)*\'|\w+|[^\s]')
GO_ESCAPES = re.compile(r"\\(?:[0-7]{3}|x[0-9A-Fa-f]{2}|u[0-9A-Fa-f]{4}|U[0-9A-Fa-f]{8}|.)")


def is_package(path, prefix):
    return path == prefix or path.startswith(prefix + "/")


def import_path(literal):
    if literal.startswith("`"):
        return literal[1:-1]

    def unescape(match):
        escape = match[0][1:]
        if escape[0] in "xuU":
            return chr(int(escape[1:], 16))
        if escape[0].isdigit():
            return chr(int(escape, 8))
        return escape

    return GO_ESCAPES.sub(unescape, literal[1:-1])


def source_imports(source):
    """Read Go import declarations across build configurations without loading packages."""
    tokens = iter(
        token for token in GO_TOKEN.findall(source) if not token.startswith(("//", "/*"))
    )
    for token in tokens:
        if token != "import":
            continue
        token = next(tokens, "")
        if token != "(":
            if not token.startswith(('"', "`")):
                token = next(tokens, "")
            if token.startswith(('"', "`")):
                yield import_path(token)
            continue
        for token in tokens:
            if token == ")":
                break
            if token.startswith(('"', "`")):
                yield import_path(token)


def forbidden_import(module, relative_path, imported):
    if is_package(imported, "grad"):
        imported_module = imported.split("/")[1] if "/" in imported else ""
        if imported_module != module:
            if imported_module not in MODULE_EDGES[module]:
                return True
            if module == "chaincode" and imported != "grad/protocol/registry":
                return True
            if "internal" in imported.split("/")[2:]:
                return True
        if module == "framework" and not relative_path.name.endswith("_test.go"):
            if relative_path.parts[0] in FRAMEWORK_DOMAIN:
                if any(is_package(imported, "grad/framework/" + outer) for outer in ("transport", "storage", "cmd", "testkit")):
                    return True
    if module in CORE | {"procurement"} and any(is_package(imported, sdk) for sdk in LLM):
        return True
    if module in CORE and is_package(imported, MCP):
        return True
    if module == "protocol" and imported in {"net/http", "net/http/httptest", "crypto/tls"}:
        return True
    if module == "framework" and relative_path.parts[0] in FRAMEWORK_DOMAIN:
        if not relative_path.name.endswith("_test.go"):
            return any(is_package(imported, driver) for driver in DRIVERS)
    if module == "experiments":
        return any(is_package(imported, driver) for driver in (
            "github.com/jackc/pgx", "github.com/hyperledger/fabric-protos-go-apiv2",
            "google.golang.org/protobuf",
        ))
    return False


def source_violations(module, relative_path, source):
    if module in CORE:
        for line_no, line in enumerate(source.splitlines(), 1):
            term = PROCUREMENT_TERMS.search(line)
            if term:
                yield f"{relative_path}:{line_no}: business-specific term {term[0]!r}"
    if module == "framework" and any(
        part.endswith("model") for part in relative_path.parts[:-1]
    ):
        yield f"{relative_path}: mirror model packages are forbidden"
    if relative_path.suffix == ".go":
        for imported in sorted(set(source_imports(source))):
            if forbidden_import(module, relative_path, imported):
                yield f"{relative_path}: forbidden import {imported}"


def go(*args):
    return subprocess.check_output(["go", *args], cwd=ROOT, text=True)


def json_objects(source) -> Iterator[dict]:
    decoder = json.JSONDecoder()
    while source := source.lstrip():
        record, end = decoder.raw_decode(source)
        yield record
        source = source[end:]


def module_violations(module):
    directory = ROOT / MODULES[module]
    for path in sorted(directory.rglob("*")):
        relative = path.relative_to(directory)
        if any(part.startswith(".") or part == "vendor" for part in relative.parts):
            continue
        if path.suffix in {".go", ".rego", ".sql"} and path.is_file():
            if "testdata" in relative.parts and path.suffix == ".go":
                continue  # Test fixtures may contain intentionally invalid Go packages.
            yield from source_violations(module, relative, path.read_text(encoding="utf-8"))

    definition = json.loads(subprocess.check_output(
        ["go", "mod", "edit", "-json"], cwd=directory, text=True,
    ))
    for dependency in definition.get("Require") or []:
        imported = dependency["Path"]
        if is_package(imported, "grad"):
            if imported not in {"grad/" + allowed for allowed in MODULE_EDGES[module]}:
                yield f"go.mod: forbidden dependency {imported}"
        elif (module in CORE | {"procurement"} and any(is_package(imported, sdk) for sdk in LLM)) or (
            module in CORE and is_package(imported, MCP)
        ):
            yield f"go.mod: forbidden dependency {imported}"


def resolved_violations(module):
    prefix = "grad/" + module
    packages = list(json_objects(go("list", "-e", "-deps", "-test", "-tags=" + BUILD_TAGS, "-json", prefix + "/...")))
    standard = {package["ImportPath"] for package in packages if package.get("Standard") or package.get("Goroot")}
    for package in packages:
        imported = package["ImportPath"]
        dependency = (package.get("Module") or {}).get("Path", "")
        if dependency != prefix and is_package(dependency, "grad"):
            if dependency not in {"grad/" + allowed for allowed in MODULE_EDGES[module]}:
                yield f"{prefix}: forbidden resolved dependency {imported}"
        if (module in CORE | {"procurement"} and any(is_package(imported, sdk) for sdk in LLM)) or (
            module in CORE and is_package(imported, MCP)
        ):
            yield f"{prefix}: forbidden resolved dependency {imported}"
        if module == "protocol" and package.get("ForTest") is None and ".test" not in imported:
            if imported == "grad/protocol/registry":
                for dep in package.get("Deps", []):
                    if dep not in standard:
                        yield f"{imported}: non-standard dependency {dep}"
        if "Error" in package:
            yield f"{imported}: {package['Error']['Err']}"


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("modules", nargs="*", metavar="module")
    args = parser.parse_args()
    modules = args.modules or MODULES
    for module in modules:
        if module not in MODULES:
            parser.error(f"unknown module {module!r}")
    violations = set()
    if not args.modules:
        workspace = json.loads(go("work", "edit", "-json"))
        use = {str(Path(entry["DiskPath"])) for entry in workspace.get("Use") or []}
        if use != set(MODULES.values()):
            violations.add(f"go.work: expected {sorted(MODULES.values())}, got {sorted(use)}")
    for module in modules:
        violations.update(f"{module}/{violation}" for violation in module_violations(module))
        violations.update(resolved_violations(module))
    if violations:
        raise SystemExit("\n".join(sorted(violations)))


if __name__ == "__main__":
    main()
