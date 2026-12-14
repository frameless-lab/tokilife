"""Start the local Core API or build its managed media manifests."""
from __future__ import annotations

import argparse
import os
import sys
from pathlib import Path

import uvicorn

from .app import create_app
from .config import ServiceConfig
from .media import scan_character


def _ensure_stdio() -> None:
    """Redirect missing stdio streams (e.g. Windows pythonw.exe) so uvicorn logging never crashes."""
    if sys.stdout is None:
        sys.stdout = open(os.devnull, "w", encoding="utf-8")
    if sys.stderr is None:
        sys.stderr = open(os.devnull, "w", encoding="utf-8")


def main() -> None:
    _ensure_stdio()
    parser = argparse.ArgumentParser(description="Feiyu local Core HTTP service")
    parser.add_argument("--config", type=Path, required=True)
    parser.add_argument("--port", type=int, default=7866)
    scan = parser.add_mutually_exclusive_group()
    scan.add_argument("--scan", metavar="CHARACTER_ID", help="index original media in the managed data directory")
    scan.add_argument("--scan-generated", metavar="CHARACTER_ID", help="index generated media in the managed data directory")
    args = parser.parse_args()
    config = ServiceConfig.load(args.config)
    character_id = args.scan or args.scan_generated
    if character_id is not None:
        if character_id not in config.characters:
            parser.error("scan character is not registered")
        count = scan_character(config, character_id, generated=args.scan_generated is not None)
        print(f"Indexed {count} assets for {character_id}")
        return
    uvicorn.run(create_app(config), host="127.0.0.1", port=args.port, workers=1, access_log=False)


if __name__ == "__main__":
    main()
