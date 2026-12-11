"""x-ray tenants and agent keys for alwayson; see alwayson-xray.sh."""
import json
import os
import pathlib
import re
import socket
import subprocess
import time
import urllib.error
import urllib.request

REPO_ROOT = pathlib.Path(__file__).resolve().parent.parent


def load_admin_token() -> str:
    token = os.environ.get("XRAY_ADMIN_TOKEN", "").strip()
    if token:
        return token
    default_file = REPO_ROOT / ".local" / "secrets" / "xray-admin.token"
    if default_file.is_file():
        token = default_file.read_text(encoding="utf-8").strip()
    if not token:
        raise SystemExit(
            "alwayson-xray: XRAY_ADMIN_TOKEN is unset and .local/secrets/xray-admin.token is missing"
        )
    return token


def ensure_kubeconfig() -> None:
    if not os.environ.get("KUBECONFIG"):
        local_kc = REPO_ROOT / ".local" / "kubeconfig-abox"
        if local_kc.is_file():
            os.environ["KUBECONFIG"] = str(local_kc)


def free_port() -> int:
    with socket.socket(socket.AF_INET, socket.SOCK_STREAM) as s:
        s.bind(("127.0.0.1", 0))
        return s.getsockname()[1]


def wait_port(port: int, timeout: float = 15.0) -> None:
    deadline = time.time() + timeout
    while time.time() < deadline:
        with socket.socket(socket.AF_INET, socket.SOCK_STREAM) as s:
            if s.connect_ex(("127.0.0.1", port)) == 0:
                return
        time.sleep(0.25)
    raise SystemExit(f"alwayson-xray: port-forward on 127.0.0.1:{port} did not become ready")


def main() -> None:
    ensure_kubeconfig()
    admin = load_admin_token()
    port = free_port()
    url = f"http://127.0.0.1:{port}/mcp/admin"

    forward = subprocess.Popen(
        ["kubectl", "-n", "xray", "port-forward", "svc/xray", f"{port}:80"],
        stdout=subprocess.DEVNULL,
        stderr=subprocess.DEVNULL,
    )

    def rpc(method, params, session=None, ident=1):
        headers = {
            "Authorization": "Bearer " + admin,
            "Content-Type": "application/json",
            "Accept": "application/json, text/event-stream",
        }
        if session:
            headers["Mcp-Session-Id"] = session
        body = {"jsonrpc": "2.0", "method": method, "params": params}
        if ident is not None:
            body["id"] = ident
        req = urllib.request.Request(url, json.dumps(body).encode(), headers)
        reply = urllib.request.urlopen(req, timeout=30)
        text = reply.read().decode()
        session = reply.headers.get("Mcp-Session-Id") or session
        if "data:" in text:
            lines = [line[5:].strip() for line in text.split("\n") if line.startswith("data:")]
            text = lines[-1] if lines else ""
        return (json.loads(text) if text.strip() else {}), session

    try:
        wait_port(port)
        _, session = rpc(
            "initialize",
            {
                "protocolVersion": "2025-06-18",
                "capabilities": {},
                "clientInfo": {"name": "abox", "version": "1"},
            },
        )
        rpc("notifications/initialized", {}, session, None)

        req_id = 2

        def call(tool, args):
            nonlocal req_id
            req_id += 1
            reply, _ = rpc("tools/call", {"name": tool, "arguments": args}, session, req_id)
            result = reply.get("result", reply.get("error", {}))
            is_err = bool(isinstance(result, dict) and result.get("isError")) or "error" in reply
            return json.dumps(result), is_err

        # One shared tenant: the leader and its sub-agents share the memory.
        name = "alwayson"
        call("tenant_create", {"tenant": name})
        # xray 2.12+ expects `tenants` as a comma-separated string (not a JSON array).
        out, failed = call("agent_create", {"agent": name, "tenants": name})
        if failed:
            out, failed = call("agent_rotate", {"agent": name})
        key = re.search(r"xat_[A-Za-z0-9_-]+", out)
        if failed or not key:
            raise SystemExit(f"alwayson-xray: no key minted for {name}")
        # Ensure grant is present even if the agent already existed before rotation.
        call("agent_grant", {"agent": name, "tenant": name})

        for namespace, secret, labels in (
            ("alwayson", "alwayson-xray", {}),
            ("ax-system", "alwayson-ate-xray", {"ax.io/credential": "true"}),
        ):
            manifest = {
                "apiVersion": "v1",
                "kind": "Secret",
                "metadata": {"name": secret, "namespace": namespace, "labels": labels},
                "stringData": {"MCP_XRAY_TOKEN": key.group(0)},
            }
            subprocess.run(
                ["kubectl", "apply", "-f", "-"],
                input=json.dumps(manifest).encode(),
                check=True,
                stdout=subprocess.DEVNULL,
            )
            print(f"x-ray agent {name}: key stored in Secret {namespace}/{secret}")
    finally:
        forward.terminate()
        try:
            forward.wait(timeout=5)
        except subprocess.TimeoutExpired:
            forward.kill()


if __name__ == "__main__":
    main()
