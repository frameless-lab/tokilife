"""Core pure-Python virtual life engine package."""

from .scene_taxonomy import (
    CANONICAL_SCENE_TAGS,
    SCENE_FALLBACK_CHAINS,
    SCENE_TAG_ALIASES,
    infer_scene_tag,
    normalize_scene_tag,
    scene_fallback_chain,
)
from .state_machine import (
    EXPLICIT_LIFE_STATUS_RE,
    EXPLICIT_MEDIA_REQUEST_RE,
    LifeConfig,
    LifeEngine,
    OUTFIT_CHANGE_RE,
    is_explicit_life_query,
    is_explicit_media_request,
    is_outfit_change_query,
    parse_life_intent,
)

__all__ = [
    "CANONICAL_SCENE_TAGS",
    "EXPLICIT_LIFE_STATUS_RE",
    "EXPLICIT_MEDIA_REQUEST_RE",
    "LifeConfig",
    "LifeEngine",
    "OUTFIT_CHANGE_RE",
    "SCENE_FALLBACK_CHAINS",
    "SCENE_TAG_ALIASES",
    "infer_scene_tag",
    "is_explicit_life_query",
    "is_explicit_media_request",
    "is_outfit_change_query",
    "normalize_scene_tag",
    "parse_life_intent",
    "scene_fallback_chain",
]
