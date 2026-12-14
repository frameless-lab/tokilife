"""Persist each key's engine state, request receipts, and deliveries together."""
from __future__ import annotations

from contextlib import contextmanager
from dataclasses import dataclass, field
import json
import os
from pathlib import Path
from tempfile import NamedTemporaryFile
from threading import Lock
from typing import Iterator

from .config import ServiceConfig


class StoredStateError(RuntimeError):
    """A stored transaction could not be loaded or committed."""


@dataclass
class Transaction:
    state: dict = field(default_factory=dict)
    requests: dict = field(default_factory=dict)
    deliveries: dict = field(default_factory=dict)
    pending_delivery_id: str | None = None

    def read(self) -> dict:
        return self.state

    def write(self, state: dict) -> None:
        self.state = state


@contextmanager
def writer_lock(config: ServiceConfig) -> Iterator[None]:
    config.data_dir.mkdir(parents=True, exist_ok=True)
    with config.managed_path(".writer.lock").open("a+b") as lockfile:
        try:
            if os.name == "nt":
                import msvcrt

                lockfile.seek(0)
                msvcrt.locking(lockfile.fileno(), msvcrt.LK_NBLCK, 1)
            else:
                import fcntl

                fcntl.flock(lockfile.fileno(), fcntl.LOCK_EX | fcntl.LOCK_NB)
        except OSError as exc:
            raise StoredStateError("Feiyu data directory already has an active writer") from exc
        # Closing the descriptor releases the OS lock even on startup failure.
        yield


def replace_json(path: Path, text: str) -> None:
    path.parent.mkdir(parents=True, exist_ok=True)
    temp_path = None
    try:
        with NamedTemporaryFile(mode="w", encoding="utf-8", dir=path.parent, delete=False) as handle:
            temp_path = Path(handle.name)
            handle.write(text)
            handle.flush()
            os.fsync(handle.fileno())
        os.replace(temp_path, path)
    finally:
        if temp_path is not None:
            temp_path.unlink(missing_ok=True)


class StateStorage:
    def __init__(self, config: ServiceConfig) -> None:
        self.config = config
        self._locks = {
            (character_id, owner_id): Lock()
            for owner_id, owner in config.owners.items()
            for character_id in owner.character_ids
        }

    def _path(self, character_id: str, owner_id: str) -> Path:
        try:
            return self.config.managed_path("states", character_id, owner_id, "life_state.json")
        except (OSError, ValueError) as exc:
            raise StoredStateError("State path is unavailable") from exc

    @contextmanager
    def transaction(self, character_id: str, owner_id: str) -> Iterator[Transaction]:
        with self._locks[character_id, owner_id]:
            path = self._path(character_id, owner_id)
            try:
                data = json.loads(path.read_text(encoding="utf-8"))
                pending = data["pending_delivery_id"]
                if data["version"] != 1 or not all(
                    isinstance(data[name], dict) for name in ("state", "requests", "deliveries")
                ) or (pending is not None and data["deliveries"][pending]["status"] not in ("RESERVED", "UNKNOWN")):
                    raise ValueError("Invalid transaction record")
                tx = Transaction(data["state"], data["requests"], data["deliveries"], pending)
            except FileNotFoundError:
                tx = Transaction()
            except (OSError, ValueError, TypeError, KeyError) as exc:
                raise StoredStateError("Stored state is unreadable") from exc
            yield tx

    def commit(self, character_id: str, owner_id: str, tx: Transaction) -> None:
        try:
            replace_json(self._path(character_id, owner_id), json.dumps({
                "version": 1,
                "state": tx.state,
                "requests": tx.requests,
                "deliveries": tx.deliveries,
                "pending_delivery_id": tx.pending_delivery_id,
            }, ensure_ascii=False, separators=(",", ":")) + "\n")
        except OSError as exc:
            raise StoredStateError("State transaction could not be committed") from exc
