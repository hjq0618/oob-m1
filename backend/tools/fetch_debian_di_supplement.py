#!/usr/bin/env python3
"""拉取并落盘 Debian d-i 存储驱动闭包（T-137）的某个内核版本。

用法（在 backend 目录）：
  python tools/fetch_debian_di_supplement.py --version 6.1.0-39 --date 20250910T000000Z
  python tools/fetch_debian_di_supplement.py --manifest-only

产物：
  dist/pxe-assets/debian-di-supplement/<ver>/<7 个 udeb>
  dist/pxe-assets/debian-di-supplement/<ver>/Packages
  dist/pxe-assets/debian-di-supplement/manifest.json   ← 运行期校验的唯一依据

设计：随包多版本。manifest.json 记录每个版本的 Packages 摘要与逐文件
sha256；后端 EnsureDebianStorageClosure 只认 manifest 里登记且摘要匹配的
版本，未登记版本直接 T-137 fail-closed。
"""

import argparse
import gzip
import hashlib
import io
import json
import os
import sys
import urllib.request

CLOSURE = [
    "kernel-image",
    "scsi-core-modules",
    "cdrom-core-modules",
    "ata-modules",
    "sata-modules",
    "scsi-modules",
    "crc-modules",
]
ARCH = "amd64"
SNAPSHOT = "https://snapshot.debian.org/archive/debian/{date}/"
INDEX_REL = "dists/bookworm/main/debian-installer/binary-amd64/Packages.gz"
POOL_REL = "pool/main/l/linux-signed-amd64/{name}"
BASE = os.path.join(os.path.dirname(os.path.abspath(__file__)), "..", "dist", "pxe-assets", "debian-di-supplement")
MANIFEST = os.path.join(BASE, "manifest.json")


def sha256_file(path):
    h = hashlib.sha256()
    with open(path, "rb") as f:
        for chunk in iter(lambda: f.read(1 << 20), b""):
            h.update(chunk)
    return h.hexdigest()


def load_manifest():
    if os.path.exists(MANIFEST):
        with open(MANIFEST, encoding="utf-8") as f:
            return json.load(f)
    return {"schema": 1, "arch": ARCH, "versions": {}}


def save_manifest(m):
    tmp = MANIFEST + ".tmp"
    with open(tmp, "w", encoding="utf-8") as f:
        json.dump(m, f, ensure_ascii=False, indent=2, sort_keys=True)
        f.write("\n")
    os.replace(tmp, MANIFEST)


def parse_stanzas(text):
    out = {}
    for block in text.strip().split("\n\n"):
        name = None
        for line in block.splitlines():
            if line.startswith("Package: "):
                name = line.split("Package: ", 1)[1].strip()
                break
        if name:
            out[name] = block
    return out


def fetch_version(version, date, dry_run=False):
    url = SNAPSHOT.format(date=date) + INDEX_REL
    print("index:", url)
    raw = urllib.request.urlopen(url, timeout=120).read()
    text = gzip.GzipFile(fileobj=io.BytesIO(raw)).read().decode("utf-8")
    stanzas = parse_stanzas(text)

    wanted = {}
    for base in CLOSURE:
        full = f"{base}-{version}-{ARCH}-di"
        if full not in stanzas:
            raise SystemExit(f"missing stanza: {full}")
        wanted[full] = stanzas[full]

    # 文件名从 stanza 的 Filename 字段取，避免猜版本号后缀。
    files = {}
    for full, st in wanted.items():
        fn = None
        for line in st.splitlines():
            if line.startswith("Filename: "):
                fn = line.split("Filename: ", 1)[1].strip()
                break
        if not fn:
            raise SystemExit(f"missing Filename: {full}")
        files[full] = os.path.basename(fn)

    out_dir = os.path.join(BASE, version)
    if not dry_run:
        os.makedirs(out_dir, exist_ok=True)

    for full, fname in files.items():
        dst = os.path.join(out_dir, fname)
        if dry_run:
            print("would fetch", fname)
            continue
        if not os.path.exists(dst):
            dl = SNAPSHOT.format(date=date) + POOL_REL.format(name=fname)
            print("fetch", dl)
            with urllib.request.urlopen(dl, timeout=180) as r, open(dst + ".tmp", "wb") as f:
                f.write(r.read())
            os.replace(dst + ".tmp", dst)
        print(f"  {fname} {os.path.getsize(dst)}B sha256={sha256_file(dst)[:12]}...")

    if dry_run:
        return

    pkg_path = os.path.join(out_dir, "Packages")
    pkg_text = "\n\n".join(wanted[k] for k in sorted(wanted)) + "\n"
    with open(pkg_path, "w", encoding="utf-8") as f:
        f.write(pkg_text)

    m = load_manifest()
    m.setdefault("versions", {})[version] = {
        "date": date,
        "packages_sha256": sha256_file(pkg_path),
        "files": {fname: sha256_file(os.path.join(out_dir, fname)) for fname in sorted(files.values())},
    }
    save_manifest(m)
    print("manifest updated:", MANIFEST)
    print("registered versions:", sorted(m["versions"]))


def main():
    ap = argparse.ArgumentParser()
    ap.add_argument("--version", help="内核版本，如 6.1.0-39")
    ap.add_argument("--date", default="20250910T000000Z", help="snapshot 日期标记")
    ap.add_argument("--dry-run", action="store_true")
    ap.add_argument("--manifest-only", action="store_true", help="只重建 manifest 的 Packages/文件摘要")
    args = ap.parse_args()

    if args.manifest_only:
        m = load_manifest()
        ver_dirs = [
            d for d in sorted(os.listdir(BASE))
            if os.path.isdir(os.path.join(BASE, d)) and os.path.exists(os.path.join(BASE, d, "Packages"))
        ]
        for ver in ver_dirs:
            d = os.path.join(BASE, ver)
            m.setdefault("versions", {}).setdefault(ver, {})
            pkg = os.path.join(d, "Packages")
            m["versions"][ver]["packages_sha256"] = sha256_file(pkg)
            files = {}
            for name in sorted(os.listdir(d)):
                if name.endswith(".udeb"):
                    files[name] = sha256_file(os.path.join(d, name))
            m["versions"][ver]["files"] = files
        save_manifest(m)
        print("manifest rebuilt:", sorted(m["versions"]))
        return

    if not args.version:
        ap.error("--version is required unless --manifest-only")
    fetch_version(args.version, args.date, dry_run=args.dry_run)


if __name__ == "__main__":
    main()
