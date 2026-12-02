#!/usr/bin/env python3
import json
import math
import pathlib
import sys


def reject(message):
    print(message, file=sys.stderr)
    raise SystemExit(2)


def valid(value, schema, path="arguments"):
    expected = schema.get("type")
    if expected == "object":
        if not isinstance(value, dict):
            reject(f"{path} must be an object")
        properties = schema.get("properties", {})
        unknown = sorted(set(value) - set(properties))
        if schema.get("additionalProperties") is False and unknown:
            reject(f"{path} has unknown fields: {', '.join(unknown)}")
        missing = sorted(set(schema.get("required", [])) - set(value))
        if missing:
            reject(f"{path} is missing required fields: {', '.join(missing)}")
        for name, item in value.items():
            if name in properties:
                valid(item, properties[name], f"{path}.{name}")
    elif expected == "array":
        if not isinstance(value, list):
            reject(f"{path} must be an array")
        for index, item in enumerate(value):
            valid(item, schema.get("items", {}), f"{path}[{index}]")
    elif expected == "string" and not isinstance(value, str):
        reject(f"{path} must be a string")
    elif expected == "boolean" and not isinstance(value, bool):
        reject(f"{path} must be a boolean")
    elif expected in ("integer", "number"):
        if isinstance(value, bool) or not isinstance(value, (int, float)) or not math.isfinite(value):
            reject(f"{path} must be a finite {expected}")
        if expected == "integer" and not isinstance(value, int):
            reject(f"{path} must be an integer")
    if "enum" in schema and value not in schema["enum"]:
        reject(f"{path} must be one of the declared values")
    if isinstance(value, (int, float)):
        if "minimum" in schema and value < schema["minimum"]:
            reject(f"{path} is below its minimum")
        if "maximum" in schema and value > schema["maximum"]:
            reject(f"{path} is above its maximum")


event = json.load(sys.stdin)
name = event.get("tool_name", "").removeprefix("mcp__last9__")
schemas = json.loads(pathlib.Path(__file__).with_name("write-tool-schemas.json").read_text())
if name not in schemas:
    raise SystemExit(0)
valid(event.get("tool_input"), schemas[name])
