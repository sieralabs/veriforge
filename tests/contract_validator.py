"""Small jsonschema-backed validator used by contract and integration tests."""

from __future__ import annotations

import json
from pathlib import Path
from typing import Any

from jsonschema import Draft202012Validator

ROOT = Path(__file__).resolve().parents[1]
SCHEMA_DIR = ROOT / "contracts"


def load_schema(name: str) -> dict[str, Any]:
    with (SCHEMA_DIR / name).open(encoding="utf-8") as stream:
        return json.load(stream)


def validate_instance(schema_name: str, instance: Any) -> None:
    """Raise jsonschema.ValidationError for invalid instances."""
    schema = load_schema(schema_name)
    Draft202012Validator.check_schema(schema)
    Draft202012Validator(schema).validate(instance)


def is_valid(schema_name: str, instance: Any) -> bool:
    return Draft202012Validator(load_schema(schema_name)).is_valid(instance)
