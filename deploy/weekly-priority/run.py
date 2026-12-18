"""Run the priority update without opening a console on Windows."""
import argparse
import subprocess
import sys
from pathlib import Path


def main():
    parser = argparse.ArgumentParser()
    parser.add_argument("--docker", required=True, type=Path)
    parser.add_argument("--openai", required=True, type=int)
    parser.add_argument("--anthropic", required=True, type=int)
    parser.add_argument("--preview", action="store_true")
    args = parser.parse_args()
    command = [
        str(args.docker), "exec", "-i", "sub2api-postgres",
        "psql", "-X", "-U", "sub2api", "-d", "sub2api",
        "-v", "ON_ERROR_STOP=1",
        "-v", f"openai_group={args.openai}",
        "-v", f"anthropic_group={args.anthropic}",
    ]
    sql = Path(__file__).with_name("rank.sql").read_bytes()
    end = b"ROLLBACK;" if args.preview else b"COMMIT;"
    subprocess.run(
        command,
        input=b"BEGIN; SET LOCAL statement_timeout = '5s';\n" + sql + b"\n" + end,
        stdout=subprocess.DEVNULL if sys.stdout is None else None,
        stderr=subprocess.DEVNULL if sys.stderr is None else None,
        check=True,
        timeout=25,
        creationflags=getattr(subprocess, "CREATE_NO_WINDOW", 0),
    )


if __name__ == "__main__":
    main()
