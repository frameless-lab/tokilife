"""Base abstractions, Data URI encoding, and proxy-isolated HTTP helpers for image generation."""
from __future__ import annotations

from abc import ABC, abstractmethod
import base64
from dataclasses import dataclass, field
import io
import json
import mimetypes
import os
from pathlib import Path
import time
from typing import Any, Callable
import urllib.error
import urllib.request

try:
    from PIL import Image  # type: ignore
except Exception:  # pragma: no cover - optional dependency
    Image = None  # type: ignore


HttpPostFn = Callable[[str, dict[str, Any], dict[str, str], str, float], dict[str, Any]]


@dataclass(slots=True)
class ImageGenResult:
    """Unified result returned by all image generation providers."""

    ok: bool
    provider: str
    model: str
    output_path: Path | None = None
    elapsed_seconds: float = 0.0
    estimated_cost_cny: float = 0.0
    estimated_cost_usd: float = 0.0
    currency: str = "CNY"
    dry_run: bool = False
    metadata: dict[str, Any] = field(default_factory=dict)
    message: str = ""

    def to_dict(self) -> dict[str, Any]:
        return {
            "ok": self.ok,
            "provider": self.provider,
            "model": self.model,
            "output_path": str(self.output_path) if self.output_path else None,
            "elapsed_seconds": round(self.elapsed_seconds, 3),
            "estimated_cost_cny": round(self.estimated_cost_cny, 4),
            "estimated_cost_usd": round(self.estimated_cost_usd, 4),
            "currency": self.currency,
            "dry_run": self.dry_run,
            "metadata": self.metadata,
            "message": self.message,
        }


def encode_image_to_data_uri(
    image_path: Path | str,
    *,
    max_dim: int = 2048,
    max_bytes: int = 30 * 1024 * 1024,
) -> str:
    """Encode a local image file to a lowercase Base64 Data URI (<= 30MB), downscaling if oversized."""
    path = Path(image_path)
    if not path.is_file():
        raise FileNotFoundError(f"参考图不存在: {path}")

    raw_bytes = path.read_bytes()
    mime, _ = mimetypes.guess_type(str(path))
    mime = (mime or "image/png").lower()
    if mime == "image/jpg":
        mime = "image/jpeg"

    if Image is not None and (len(raw_bytes) > max_bytes or (max_dim > 0 and len(raw_bytes) > 4 * 1024 * 1024)):
        try:
            with Image.open(io.BytesIO(raw_bytes)) as img:
                w, h = img.size
                needs_resize = max_dim > 0 and max(w, h) > max_dim
                needs_compress = len(raw_bytes) > max_bytes
                if needs_resize or needs_compress:
                    work = img.copy()
                    if needs_resize:
                        work.thumbnail((max_dim, max_dim))
                    buf = io.BytesIO()
                    if work.mode in ("RGBA", "LA") and mime == "image/png" and not needs_compress:
                        work.save(buf, format="PNG", optimize=True)
                        mime = "image/png"
                    else:
                        if work.mode not in ("RGB", "L"):
                            work = work.convert("RGB")
                        work.save(buf, format="JPEG", quality=88, optimize=True)
                        mime = "image/jpeg"
                    raw_bytes = buf.getvalue()
        except Exception:
            # Fall back to raw bytes if Pillow cannot decode the fixture/image
            pass

    if len(raw_bytes) > max_bytes:
        raise ValueError(f"参考图 {path.name} 体积 ({len(raw_bytes)} bytes) 超过 30MB 上限。")

    encoded = base64.b64encode(raw_bytes).decode("ascii")
    return f"data:{mime};base64,{encoded}"


DOMESTIC_NO_PROXY_HOSTS = (
    "ark.cn-beijing.volces.com",
    "api.minimax.chat",
    "127.0.0.1",
    "localhost",
)


def ensure_compact_no_proxy(extra_hosts: tuple[str, ...] = DOMESTIC_NO_PROXY_HOSTS) -> str:
    """Ensure NO_PROXY and no_proxy contain domestic endpoints/localhost in compact no-space format."""
    raw = os.environ.get("NO_PROXY") or os.environ.get("no_proxy") or ""
    items: list[str] = []
    seen: set[str] = set()
    for part in [*raw.split(","), *extra_hosts]:
        host = part.strip()
        if host and host not in seen:
            seen.add(host)
            items.append(host)
    compact = ",".join(items)
    os.environ["NO_PROXY"] = compact
    os.environ["no_proxy"] = compact
    return compact


def post_json(
    url: str,
    payload: dict[str, Any],
    headers: dict[str, str],
    *,
    proxy_mode: str = "direct",
    timeout: float = 180.0,
) -> dict[str, Any]:
    """Send a JSON POST request with explicit proxy isolation ('direct' or 'env')."""
    body = json.dumps(payload, ensure_ascii=False).encode("utf-8")
    req_headers = {"Content-Type": "application/json", **headers}
    req = urllib.request.Request(url, data=body, headers=req_headers, method="POST")

    if proxy_mode == "direct":
        # Explicitly ignore HTTP_PROXY / HTTPS_PROXY / ALL_PROXY environment variables
        ensure_compact_no_proxy()
        opener = urllib.request.build_opener(urllib.request.ProxyHandler({}))
    else:
        opener = urllib.request.build_opener()

    try:
        with opener.open(req, timeout=timeout) as resp:
            raw = resp.read().decode("utf-8", errors="replace")
            return json.loads(raw) if raw.strip() else {}
    except urllib.error.HTTPError as exc:
        err_body = exc.read().decode("utf-8", errors="replace") if exc.fp else str(exc)
        raise RuntimeError(f"HTTP {exc.code} from {url}: {err_body}") from exc
    except urllib.error.URLError as exc:
        raise RuntimeError(f"Network error calling {url}: {exc.reason}") from exc


def download_binary(
    url: str,
    *,
    proxy_mode: str = "direct",
    timeout: float = 180.0,
) -> bytes:
    """Download binary bytes (e.g., generated image URL) respecting proxy_mode."""
    req = urllib.request.Request(url, method="GET")
    if proxy_mode == "direct":
        ensure_compact_no_proxy()
    opener = (
        urllib.request.build_opener(urllib.request.ProxyHandler({}))
        if proxy_mode == "direct"
        else urllib.request.build_opener()
    )
    with opener.open(req, timeout=timeout) as resp:
        return resp.read()


class BaseImageProvider(ABC):
    """Abstract base class for configurable image generation drivers."""

    provider_name: str = "base"
    default_proxy_mode: str = "direct"

    def __init__(
        self,
        config: dict[str, Any] | None = None,
        *,
        http_post: HttpPostFn | None = None,
    ) -> None:
        self.config: dict[str, Any] = dict(config or {})
        self.model: str = str(self.config.get("model") or "")
        self.proxy_mode: str = str(self.config.get("proxy_mode") or self.default_proxy_mode).strip().lower()
        if self.proxy_mode not in ("direct", "env"):
            self.proxy_mode = self.default_proxy_mode
        self.unit_price_cny: float = float(self.config.get("unit_price_cny") or 0.0)
        self.unit_price_usd: float = float(self.config.get("unit_price_usd") or 0.0)
        self.currency: str = str(self.config.get("currency") or ("USD" if self.unit_price_usd > 0 and self.unit_price_cny == 0 else "CNY"))
        self.timeout: float = float(self.config.get("timeout_seconds") or 180.0)
        self._http_post = http_post

    def estimate_cost(
        self,
        count: int = 1,
        *,
        size: str = "1024x1024",
        transparent: bool = False,
        ref_count: int = 0,
    ) -> dict[str, Any]:
        """Estimate total generation cost for `count` images."""
        n = max(0, int(count))
        return {
            "provider": self.provider_name,
            "model": self.model,
            "count": n,
            "ref_count": max(0, int(ref_count)),
            "size": size,
            "transparent": transparent,
            "unit_price_cny": round(self.unit_price_cny, 4),
            "unit_price_usd": round(self.unit_price_usd, 4),
            "total_cny": round(self.unit_price_cny * n, 4),
            "total_usd": round(self.unit_price_usd * n, 4),
            "currency": self.currency,
            "proxy_mode": self.proxy_mode,
            "warnings": [],
        }

    def _post(self, url: str, payload: dict[str, Any], headers: dict[str, str]) -> dict[str, Any]:
        if self._http_post is not None:
            return self._http_post(url, payload, headers, self.proxy_mode, self.timeout)
        return post_json(url, payload, headers, proxy_mode=self.proxy_mode, timeout=self.timeout)

    def _save_image_from_response(
        self,
        resp: dict[str, Any],
        output_path: Path,
    ) -> Path:
        """Extract base64 or URL image from common API responses and write to output_path."""
        output_path.parent.mkdir(parents=True, exist_ok=True)
        b64_data: str | None = None
        image_url: str | None = None

        data_list = resp.get("data")
        if isinstance(data_list, list) and data_list:
            first = data_list[0]
            if isinstance(first, dict):
                b64_data = first.get("b64_json") or first.get("base64")
                image_url = first.get("url")
        if not b64_data and isinstance(resp.get("images"), list) and resp["images"]:
            first_img = resp["images"][0]
            if isinstance(first_img, str):
                if first_img.startswith("data:"):
                    b64_data = first_img.split(",", 1)[-1]
                elif first_img.startswith("http"):
                    image_url = first_img
                else:
                    b64_data = first_img
            elif isinstance(first_img, dict):
                b64_data = first_img.get("b64_json") or first_img.get("base64")
                image_url = first_img.get("url")
        if not b64_data and isinstance(resp.get("data"), dict):
            image_urls = resp["data"].get("image_urls")
            if isinstance(image_urls, list) and image_urls:
                image_url = str(image_urls[0])
            b64_data = resp["data"].get("b64_json") or resp["data"].get("image_base64")

        if b64_data:
            output_path.write_bytes(base64.b64decode(b64_data))
            return output_path
        if image_url:
            output_path.write_bytes(download_binary(image_url, proxy_mode=self.proxy_mode, timeout=self.timeout))
            return output_path

        raise RuntimeError(f"{self.provider_name} 响应中未包含 b64_json 或图片 URL: {list(resp.keys())}")

    def generate(
        self,
        prompt: str,
        *,
        ref_images: list[Path] | None = None,
        output_path: Path | None = None,
        size: str = "1024x1024",
        transparent: bool = False,
        dry_run: bool = False,
        **kwargs: Any,
    ) -> ImageGenResult:
        """Execute image generation (or dry_run validation) and return ImageGenResult."""
        t0 = time.perf_counter()
        refs = [Path(p) for p in (ref_images or [])]
        est = self.estimate_cost(1, size=size, transparent=transparent, ref_count=len(refs))
        result = self._generate_impl(
            prompt=prompt,
            ref_images=refs,
            output_path=output_path,
            size=size,
            transparent=transparent,
            dry_run=dry_run,
            **kwargs,
        )
        result.elapsed_seconds = time.perf_counter() - t0
        if result.estimated_cost_cny == 0.0 and not dry_run:
            result.estimated_cost_cny = est["total_cny"]
        if result.estimated_cost_usd == 0.0 and not dry_run:
            result.estimated_cost_usd = est["total_usd"]
        return result

    @abstractmethod
    def _generate_impl(
        self,
        *,
        prompt: str,
        ref_images: list[Path],
        output_path: Path | None,
        size: str,
        transparent: bool,
        dry_run: bool,
        **kwargs: Any,
    ) -> ImageGenResult:
        """Provider-specific generation implementation."""
