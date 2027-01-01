"""Build the API and release pages from the same inputs as the controller."""

import json
import re
import subprocess
from pathlib import Path

import yaml
from mkdocs.structure.files import File

REPO = "https://github.com/petersapountzis/kohort"
CHARTS = {"kohort": "install.md", "kohort-gateway": "install-gateway.md"}


def git(*args):
    return subprocess.check_output(["git", *args], text=True)


def read(path, tag):
    return git("show", f"{tag}:{path}") if tag else Path(path).read_text()


def cell(value):
    return " ".join(str(value).split()).replace("|", r"\|")


def fields(schema, prefix=""):
    for key, prop in schema.get("properties", {}).items():
        path = f"{prefix}{key}"
        required = "required" if key in schema.get("required", []) else "optional"
        kind = prop.get("type", "value")
        details = [cell(prop.get("description", ""))]
        for constraint in ("default", "enum", "minimum", "maximum", "maxItems"):
            if constraint in prop:
                details.append(f"{constraint} `{cell(json.dumps(prop[constraint]))}`")
        yield f"| `{path}` | {kind}, {required} | {' · '.join(filter(None, details))} |"
        if kind == "array":
            yield from fields(prop["items"], path + "[].")
        else:
            yield from fields(prop, path + ".")


def schema_page(crd):
    version = next(v for v in crd["versions"] if v["storage"])
    schema = version["schema"]["openAPIV3Schema"]
    yield f"# {crd['names']['kind']}\n"
    yield f"Generated from `{crd['group']}/{version['name']}`. Required fields apply within their parent object.\n"
    for name in ("spec", "status"):
        if name in schema["properties"]:
            yield f"## {name}\n"
            yield "| Field | Type | Description and constraints |"
            yield "| --- | --- | --- |"
            yield from fields(schema["properties"][name], name + ".")
            yield ""


def helm_page(tag):
    yield "# Helm values\n"
    yield "Override these defaults with `helm upgrade --install -f values.yaml`. Set `targetNamespace` for the gateway.\n"
    for chart in CHARTS:
        yield f"## {chart}\n"
        yield "```yaml"
        yield read(f"charts/{chart}/values.yaml", tag).rstrip()
        yield "```\n"


def on_files(files, config):
    versions = config.nav[-1]["Versions"]
    del versions[1:]  # Rebuild the navigation on each live reload.
    tags = [
        t
        for t in git("tag", "--sort=-version:refname").splitlines()
        if re.fullmatch(r"v\d+\.\d+\.\d+[-.\w]*", t)
    ]
    links = ["# Documentation versions\n", "[Development branch](../index.md)\n"]
    for tag in ["", *tags]:
        base = f"versions/{tag}/" if tag else ""
        pages = {}
        if tag:
            paths = git(
                "ls-tree", "-r", "--name-only", tag, "docs", "config/crd/bases"
            ).splitlines()
            for path in paths:
                if (
                    path.startswith("docs/")
                    and path.endswith(".md")
                    and path != "docs/index.md"
                ):
                    pages[path[5:]] = read(path, tag)
            schemas = [
                p
                for p in paths
                if p.endswith(".yaml") and p.startswith("config/crd/bases/")
            ]
        else:
            schemas = sorted(Path("config/crd/bases").glob("*.yaml"))
        for chart, dest in CHARTS.items():
            pages[dest] = read(f"charts/{chart}/README.md", tag)
        for path in schemas:
            crd = yaml.safe_load(read(path, tag))["spec"]
            dest = "reference/" + crd["names"]["kind"].lower() + ".md"
            pages[dest] = "\n".join(schema_page(crd))
        pages["reference/helm.md"] = "\n".join(helm_page(tag))
        if tag:
            links.append(f"- [{tag}]({tag}/install.md)")
            versions.append({tag: [base + key for key in sorted(pages)]})
        for path, content in pages.items():
            if tag:
                up = "../" * (path.count("/") + 1)
                content = (
                    f'!!! info "Release {tag}"\n    [All versions]({up}index.md)\n\n'
                    + content
                )
            files.append(File.generated(config, base + path, content=content))
    files.append(File.generated(config, "versions/index.md", content="\n".join(links)))
    return files


def on_page_markdown(markdown, page, **kwargs):
    path = page.file.src_uri
    ref = path.split("/")[1] if path.startswith("versions/v") else "main"
    if "/" not in path or ref != "main":
        for chart, dest in CHARTS.items():
            markdown = markdown.replace(f"](../charts/{chart}/README.md)", f"]({dest})")
        markdown = re.sub(
            r"\]\(\.\./((?:examples/|config/|api/|internal/|\.github/|Taskfile)[^)]*)\)",
            lambda m: (
                f"]({REPO}/{'tree' if m[1].endswith('/') else 'blob'}/{ref}/{m[1]})"
            ),
            markdown,
        )
        markdown = markdown.replace(f"{REPO}/blob/main/", f"{REPO}/blob/{ref}/")
    return markdown
