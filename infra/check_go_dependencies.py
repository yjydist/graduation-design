"""Check resolved Go package graphs, including test-only and build-tagged project dependencies."""

import subprocess

BUILD_TAGS = "db,fabriclive"


def dependencies(package, *, tests=False, tags=""):
    # Exclude Go's synthetic test executables and annotated test variants.
    template = "{{if and (not .Standard) (not .ForTest)}}{{.ImportPath}}{{end}}"
    args = ["go", "list", "-deps", "-f", template]
    if tags:
        args.append(f"-tags={tags}")
    if tests:
        args.append("-test")
    names = subprocess.check_output([*args, package], text=True).splitlines()
    return {name for name in names if name and not name.endswith(".test")}


def direct_imports(package, *, tags=""):
    template = (
        '{{range .Imports}}{{.}}{{"\\n"}}{{end}}'
        '{{range .TestImports}}{{.}}{{"\\n"}}{{end}}'
        '{{range .XTestImports}}{{.}}{{"\\n"}}{{end}}'
    )
    args = ["go", "list", "-f", template]
    if tags:
        args.append(f"-tags={tags}")
    return {name for name in subprocess.check_output([*args, package], text=True).splitlines() if name}


def check(module, allowed_modules, *, allowed_packages=()):
    allowed_pkgs = set(allowed_packages)
    packages = dependencies(f"grad/{module}/...", tests=True, tags=BUILD_TAGS)
    forbidden = {
        p for p in packages
        if p.startswith("grad/")
        and p.split("/")[1] not in allowed_modules
        and p not in allowed_pkgs
    }
    if forbidden:
        raise SystemExit(f"{module} has forbidden dependencies: {', '.join(sorted(forbidden))}")


if __name__ == "__main__":
    check("protocol", {"protocol"})
    check("chaincode", {"chaincode"}, allowed_packages={"grad/protocol/registry"})
    check("platform", {"platform", "protocol"})
    check("experiments", {"experiments", "platform", "protocol"})
    internal_imports = {
        p for p in direct_imports("grad/experiments/...", tags=BUILD_TAGS)
        if p == "grad/platform/internal" or p.startswith("grad/platform/internal/")
    }
    if internal_imports:
        raise SystemExit(f"experiments directly imports platform internal packages: {', '.join(sorted(internal_imports))}")
    registry = "grad/protocol/registry"
    external = dependencies(registry) - {registry}
    if external:
        raise SystemExit(f"{registry} requires non-standard packages: {', '.join(sorted(external))}")
    forbidden_protocol_transport = {"net/http", "net/http/httptest", "crypto/tls"}
    protocol_transport = direct_imports("grad/protocol/...") & forbidden_protocol_transport
    if protocol_transport:
        raise SystemExit(f"grad/protocol must not import transport packages: {', '.join(sorted(protocol_transport))}")
