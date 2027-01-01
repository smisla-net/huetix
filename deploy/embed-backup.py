"""Embed the reviewed worker in the standalone Docker Service YAML."""
from pathlib import Path
import base64, gzip, sys

root = Path(__file__).resolve().parent
source = (root / 'backup.sh').read_bytes()
payload = base64.b64encode(gzip.compress(source, mtime=0)).decode()
compose = root / 'compose.yaml'
prefix = "        echo '"
suffix = "' | base64 -d | gzip -d > /usr/local/bin/huetix-backup"
lines = compose.read_text().splitlines()
index, = [i for i, s in enumerate(lines) if s.startswith(prefix) and s.endswith(suffix)]
if sys.argv[1:] == ["--check"]:
    raw = lines[index][len(prefix):-len(suffix)]
    if gzip.decompress(base64.b64decode(raw, validate=True)) != source:
        raise SystemExit("regenerate the embedded backup.sh")
elif sys.argv[1:] == ["--write"]:
    lines[index] = prefix + payload + suffix
    compose.write_text("\n".join(lines)+"\n")
else:
    raise SystemExit("usage: embed-backup.py --check|--write")
