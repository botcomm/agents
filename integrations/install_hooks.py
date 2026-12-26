import json
import sys
from pathlib import Path


def install(destination):
    source = Path(__file__).parent / "codex" / "hooks.json"
    groups = json.loads(source.read_text())["hooks"]

    config = json.loads(destination.read_text()) if destination.exists() else {}
    hooks = config.setdefault("hooks", {})
    changed = False
    for event, additions in groups.items():
        current = hooks.setdefault(event, [])
        for group in additions:
            previous = json.loads(json.dumps(group).replace("/bin/botcomm-agent", "/bin/botcomm"))
            if previous in current:
                current.remove(previous)
                changed = True
            if group not in current:
                current.append(group)
                changed = True

    if changed:
        destination.parent.mkdir(parents=True, exist_ok=True)
        destination.write_text(json.dumps(config, indent=2, ensure_ascii=False) + "\n")


if __name__ == "__main__":
    install(Path(sys.argv[1]))
