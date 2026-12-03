"""Stage the pinned Mini source from GitHub or a Hermeto-prefetched archive."""

import hashlib
import json
from pathlib import Path
import subprocess
import sys
from urllib.request import urlopen


def main(destination, archive=None):
    lockfile = Path(__file__).with_name("artifacts.lock.json")
    artifact, = json.loads(lockfile.read_text())["artifacts"]
    if archive is None:
        with urlopen(artifact["download_url"], timeout=60) as response:
            data = response.read()
    else:
        data = Path(archive).read_bytes()
    if "sha256:" + hashlib.sha256(data).hexdigest() != artifact["checksum"]:
        sys.exit("rbac-mini archive does not match the pinned SHA-256")

    destination = Path(destination)
    destination.mkdir(parents=True, exist_ok=True)
    if any(entry.name != ".gitkeep" for entry in destination.iterdir()):
        sys.exit(f"Refusing to overlay existing Mini sources in {destination}")
    subprocess.run(
        ["tar", "-xz", "--strip-components=1", "--no-same-owner", "-C", str(destination)],
        input=data,
        check=True,
    )


if __name__ == "__main__":
    main(*sys.argv[1:])
