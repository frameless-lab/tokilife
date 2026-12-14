"""Trusted Studio bindings. An installed CLI driver is not an enabled Studio channel."""
from __future__ import annotations

from dataclasses import dataclass
from typing import Any, Mapping

from tools.studio_webui.settings import SEEDREAM_PROVIDER


@dataclass(frozen=True)
class StudioModel:
    id: str
    label: str
    eta: tuple[int, int]
    transparent_eta: tuple[int, int] | None = None
    max_refs: int | None = None  # None means the driver owns the limit.

    def validate(self, transparent: bool, ref_count: int) -> None:
        if transparent and self.transparent_eta is None:
            raise ValueError(f"{self.label} 不支持透明底，请更换模型。")
        if self.max_refs is not None and ref_count > self.max_refs:
            raise ValueError(f"{self.label} 最多支持 {self.max_refs} 张参考图（含画风锚）。")

    def timing(self, transparent: bool) -> dict[str, Any]:
        low, high = self.transparent_eta if transparent and self.transparent_eta else self.eta
        return {
            "eta_text": f"预计 ~{low}–{high} 秒",
            "eta_min_sec": low, "eta_max_sec": high,
        }

    def public(self) -> dict[str, Any]:
        return {
            "id": self.id, "label": self.label,
            "supports_transparent": self.transparent_eta is not None,
            "supports_multi_reference": self.max_refs is None or self.max_refs > 1,
            "max_refs": self.max_refs,
            "eta_standard": self.timing(False)["eta_text"],
            "eta_transparent": self.timing(True)["eta_text"] if self.transparent_eta else "不支持透明底",
            "long_wait": self.eta[1] >= 60,
            "long_wait_transparent": bool(self.transparent_eta and self.transparent_eta[1] >= 60),
        }


@dataclass(frozen=True)
class StudioChannel:
    id: str
    provider: str
    label: str
    key_env: str
    models: tuple[StudioModel, ...]
    stage_models: Mapping[str, str]
    timeout_floor: int = 0

    def __post_init__(self) -> None:
        ids = {model.id for model in self.models}
        if not ids or "" in ids or len(ids) != len(self.models) or not ids.issuperset(self.stage_models.values()):
            raise ValueError("请检查 Studio 渠道的模型列表与配方绑定。")

    def driver_config(self, base: dict) -> dict:
        # Only the trusted server binding can choose a driver and its endpoint.
        options = dict((base.get("providers") or {}).get(self.provider) or {})
        if self.id != self.provider:
            options.pop("api_key_env", None)
            options.update((base.get("channels") or {}).get(self.id) or {})
        # Credentials are resolved only for a live job, never from another channel's defaults.
        options.pop("api_key", None)
        options["api_key_env"] = str(options.get("api_key_env") or self.key_env).strip()
        if self.timeout_floor:
            options["timeout_seconds"] = max(self.timeout_floor, float(options.get("timeout_seconds") or 0))
        return {"default_provider": self.provider, "providers": {self.provider: options}}

    def check_route(self, provider: str = "", channel: str = "") -> None:
        if provider.strip() not in ("", self.provider) or channel.strip() not in ("", self.id):
            raise ValueError("此渠道未在 Studio 设置中启用，已停止提交，请检查任务来源。")

    def model(self, name: str) -> StudioModel:
        name = name.strip() or self.models[0].id
        for model in self.models:
            if model.id == name:
                return model
        raise ValueError(f"{self.label} 未启用模型 {name}，请检查任务来源。")

    def public(self) -> dict[str, Any]:
        return {
            "channel": {"id": self.id, "provider": self.provider, "label": self.label},
            "default_provider": self.provider,
            "providers": [self.provider],
            "models": [model.public() for model in self.models],
        }


_FLASH = "doubao-seedream-5-0-flash-260915"
_FLAGSHIP = "doubao-seedream-5-5-261028"

DEFAULT_CHANNEL = StudioChannel(
    id=SEEDREAM_PROVIDER, provider=SEEDREAM_PROVIDER, label="火山方舟", key_env="ARK_API_KEY",
    models=(
        StudioModel(_FLASH, "Seedream 5.0 Flash", (10, 15)),
        StudioModel(_FLAGSHIP, "Seedream 5.5 旗舰", (20, 30), (60, 90)),
    ),
    stage_models={
        "stage_1": _FLAGSHIP, "stage_2": _FLAGSHIP, "stage_3a": _FLASH,
        "stage_3b": _FLASH, "stage_4": _FLAGSHIP,
    },
    timeout_floor=180,
)
