#!/usr/bin/env python3
import json
import math
import pathlib
import sys


def reject(message):
    print(message, file=sys.stderr)
    raise SystemExit(2)


def invalid(value, schema, path="arguments"):
    if "const" in schema and value != schema["const"]:
        return f"{path} must equal the declared value"
    if "enum" in schema and value not in schema["enum"]:
        return f"{path} must be one of the declared values"
    if "allOf" in schema:
        for subschema in schema["allOf"]:
            message = invalid(value, subschema, path)
            if message:
                return message
    if "anyOf" in schema and not any(invalid(value, subschema, path) is None for subschema in schema["anyOf"]):
        return f"{path} does not match any allowed schema"
    if "not" in schema and invalid(value, schema["not"], path) is None:
        return f"{path} matches a forbidden schema"
    if "if" in schema:
        branch = "then" if invalid(value, schema["if"], path) is None else "else"
        if branch in schema:
            message = invalid(value, schema[branch], path)
            if message:
                return message

    expected = schema.get("type")
    if isinstance(expected, list):
        if not any(invalid(value, {**schema, "type": item}, path) is None for item in expected):
            return f"{path} must match one of the declared types"
        return None
    object_keywords = ("properties", "required", "additionalProperties")
    if expected == "object" or (isinstance(value, dict) and any(key in schema for key in object_keywords)):
        if not isinstance(value, dict):
            return f"{path} must be an object"
        properties = schema.get("properties", {})
        unknown = sorted(set(value) - set(properties))
        if schema.get("additionalProperties") is False and unknown:
            return f"{path} has unknown fields: {', '.join(unknown)}"
        missing = sorted(set(schema.get("required", [])) - set(value))
        if missing:
            return f"{path} is missing required fields: {', '.join(missing)}"
        for name, item in value.items():
            if name in properties:
                message = invalid(item, properties[name], f"{path}.{name}")
            elif isinstance(schema.get("additionalProperties"), dict):
                message = invalid(item, schema["additionalProperties"], f"{path}.{name}")
            else:
                message = None
            if message:
                return message
    elif expected == "array":
        if not isinstance(value, list):
            return f"{path} must be an array"
        for index, item in enumerate(value):
            message = invalid(item, schema.get("items", {}), f"{path}[{index}]")
            if message:
                return message
    elif expected == "string" and not isinstance(value, str):
        return f"{path} must be a string"
    elif expected == "boolean" and not isinstance(value, bool):
        return f"{path} must be a boolean"
    elif expected == "null" and value is not None:
        return f"{path} must be null"
    elif expected in ("integer", "number"):
        if isinstance(value, bool) or not isinstance(value, (int, float)) or (isinstance(value, float) and not math.isfinite(value)):
            return f"{path} must be a finite {expected}"
        if expected == "integer" and isinstance(value, float) and not value.is_integer():
            return f"{path} must be an integer"
    if isinstance(value, (int, float)):
        if "minimum" in schema and value < schema["minimum"]:
            return f"{path} is below its minimum"
        if "maximum" in schema and value > schema["maximum"]:
            return f"{path} is above its maximum"
    return None


def valid(value, schema, path="arguments"):
    message = invalid(value, schema, path)
    if message:
        reject(message)


def parse_envelope(text):
    """Return (tool name, arguments) from a hook event, or None when the
    event is malformed: the host owns the envelope, so only arguments of a
    well-formed Last9 write event are ever denied."""
    try:
        event = json.loads(text)
    except json.JSONDecodeError:
        return None
    if not isinstance(event, dict):
        return None
    name, arguments = event.get("tool_name"), event.get("tool_input")
    if not isinstance(name, str) or not isinstance(arguments, dict):
        return None
    return name.removeprefix("mcp__last9__"), arguments


envelope = parse_envelope(sys.stdin.read())
if envelope is None:
    raise SystemExit(0)
name, arguments = envelope
schemas = json.loads(pathlib.Path(__file__).with_name("write-tool-schemas.json").read_text())
if name not in schemas:
    raise SystemExit(0)
valid(arguments, schemas[name])
