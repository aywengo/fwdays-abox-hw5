#!/usr/bin/env python3
"""Load a local Docker image into Agent Substrate's atelet image-cache on KinD worker nodes.

Agent Substrate requires ActorTemplate images to be pinned by @sha256 digest and
atelet pulls them from an HTTPS OCI registry unless already cached under
/var/lib/ate/image-cache. This helper pre-populates /var/lib/ate/image-cache on
each KinD worker node directly from `docker save` so local ARM64 builds run as
AX Tasks without pushing to a remote registry.
"""
import gzip
import hashlib
import io
import json
import os
import subprocess
import sys
import tarfile
import tempfile


def kind_worker_nodes(cluster: str) -> list[str]:
    out = subprocess.check_output(
        ["docker", "ps", "--filter", f"label=io.x-k8s.kind.cluster={cluster}", "--format", "{{.Names}}"],
        text=True,
    )
    nodes = [n.strip() for n in out.splitlines() if n.strip() and "control-plane" not in n]
    if not nodes:
        raise SystemExit(f"ate-load-image: no worker nodes found for kind cluster {cluster!r}")
    return nodes


def docker_exec(node: str, script: str, stdin_bytes: bytes | None = None) -> None:
    subprocess.run(
        ["docker", "exec", "-i", node, "sh", "-eu", "-c", script],
        input=stdin_bytes,
        check=True,
    )


def main() -> None:
    if len(sys.argv) < 2:
        raise SystemExit("usage: ate-load-image.py <image-ref> [kind-cluster-name]")
    image_ref = sys.argv[1]
    cluster = sys.argv[2] if len(sys.argv) > 2 else "abox"
    repo = image_ref.split("@")[0]
    if ":" in repo.split("/")[-1]:
        repo = repo.rsplit(":", 1)[0]

    nodes = kind_worker_nodes(cluster)

    with tempfile.TemporaryDirectory() as tmp:
        tar_path = os.path.join(tmp, "image.tar")
        subprocess.run(["docker", "save", "-o", tar_path, image_ref], check=True)

        with tarfile.open(tar_path, "r") as tf:
            manifest_list = json.loads(tf.extractfile("manifest.json").read().decode("utf-8"))
            entry = manifest_list[0]
            cfg_bytes = tf.extractfile(entry["Config"]).read()
            cfg_obj = json.loads(cfg_bytes.decode("utf-8"))
            cfg = cfg_obj.get("config", {})
            diff_ids = cfg_obj["rootfs"]["diff_ids"]
            layer_paths = entry["Layers"]
            if len(layer_paths) != len(diff_ids):
                raise SystemExit("ate-load-image: mismatch between Layers and rootfs.diff_ids")

            # Use a deterministic sha256 digest derived from the config + diff_ids
            # (or the OCI manifest digest if present in oci-layout).
            digest_hex = None
            try:
                index_obj = json.loads(tf.extractfile("index.json").read().decode("utf-8"))
                manifests = index_obj.get("manifests", [])
                if manifests and manifests[0].get("digest", "").startswith("sha256:"):
                    digest_hex = manifests[0]["digest"].split(":", 1)[1]
            except KeyError:
                pass
            if not digest_hex:
                digest_hex = hashlib.sha256(cfg_bytes).hexdigest()

            ate_manifest = {
                "version": 1,
                "config": {
                    k: v
                    for k, v in {
                        "Entrypoint": cfg.get("Entrypoint"),
                        "Cmd": cfg.get("Cmd"),
                        "Env": cfg.get("Env"),
                        "User": cfg.get("User"),
                        "WorkingDir": cfg.get("WorkingDir"),
                    }.items()
                    if v
                },
                "diffIDs": diff_ids,
            }
            ate_manifest_bytes = json.dumps(ate_manifest, indent=2).encode("utf-8")

            for layer_path, diff_id in zip(layer_paths, diff_ids):
                diff_hex = diff_id.split(":", 1)[1]
                raw_layer = tf.extractfile(layer_path).read()
                if raw_layer[:2] == b"\x1f\x8b":
                    raw_layer = gzip.decompress(raw_layer)

                # Compute total uncompressed size & filter whiteouts if any
                size = 0
                with tarfile.open(fileobj=io.BytesIO(raw_layer), mode="r:*") as ltf:
                    for m in ltf.getmembers():
                        size += max(m.size, 0)
                if size == 0:
                    size = len(raw_layer)

                for node in nodes:
                    setup_script = f"""
dir="/var/lib/ate/image-cache/layers/sha256/{diff_hex}"
if [ -f "$dir/finalized" ]; then
  exit 0
fi
rm -rf "$dir"
mkdir -p "$dir/fs"
tar -xf - -C "$dir/fs"
printf '{{"version":1}}' > "$dir/whiteouts.json"
printf '%s' "{size}" > "$dir/size"
: > "$dir/finalized"
chmod 0700 "$dir"
chmod 0755 "$dir/fs"
"""
                    docker_exec(node, setup_script, stdin_bytes=raw_layer)

            for node in nodes:
                m_script = f"""
mkdir -p /var/lib/ate/image-cache/manifests/sha256
cat > "/var/lib/ate/image-cache/manifests/sha256/{digest_hex}.json"
chmod 0600 "/var/lib/ate/image-cache/manifests/sha256/{digest_hex}.json"
"""
                docker_exec(node, m_script, stdin_bytes=ate_manifest_bytes)

    pinned = f"{repo}@sha256:{digest_hex}"
    print(pinned)


if __name__ == "__main__":
    main()
