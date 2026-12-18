#!/usr/bin/env python3
"""
validate_config.py - Validates Helm values, JSON schema, and marketplace profiles
for Qubesight (MKT-01).
"""

import sys
import os
import json
import re

try:
    import yaml
except ImportError:
    yaml = None

def parse_simple_yaml(text):
    lines = []
    for line in text.splitlines():
        stripped = line.strip()
        if not stripped or stripped.startswith("#"):
            continue
        # handle inline comments
        in_quote = False
        q_char = ""
        cut_idx = -1
        for i, c in enumerate(line):
            if c in ("\"", "'"):
                if not in_quote:
                    in_quote = True
                    q_char = c
                elif q_char == c:
                    in_quote = False
            elif c == "#" and not in_quote:
                cut_idx = i
                break
        if cut_idx != -1:
            line = line[:cut_idx]
        if line.strip():
            indent = len(line) - len(line.lstrip(" "))
            lines.append((indent, line.strip()))

    def parse_scalar(val):
        val = val.strip()
        if not val:
            return ""
        if val in ("true", "True"):
            return True
        if val in ("false", "False"):
            return False
        if val in ("null", "None", "~"):
            return None
        if val == "[]":
            return []
        if val == "{}":
            return {}
        if (val.startswith("\"") and val.endswith("\"")) or (val.startswith("'") and val.endswith("'")):
            return val[1:-1]
        if (val.startswith("[") and val.endswith("]")) or (val.startswith("{") and val.endswith("}")):
            try:
                return json.loads(val)
            except Exception:
                return val
        try:
            return int(val)
        except ValueError:
            try:
                return float(val)
            except ValueError:
                return val

    def parse_block(idx, min_indent):
        if idx >= len(lines):
            return {}, idx
        target_indent = lines[idx][0]
        if target_indent < min_indent:
            return {}, idx

        if lines[idx][1].startswith("- "):
            res_list = []
            while idx < len(lines):
                c_indent, c_line = lines[idx]
                if c_indent < min_indent:
                    break
                if c_indent == target_indent and c_line.startswith("- "):
                    item_text = c_line[2:].strip()
                    idx += 1
                    if not item_text:
                        nested, idx = parse_block(idx, target_indent + 1)
                        res_list.append(nested)
                    elif ":" in item_text:
                        sub_dict = {}
                        k, v = item_text.split(":", 1)
                        v = v.strip()
                        if v:
                            sub_dict[k.strip()] = parse_scalar(v)
                        else:
                            nested, idx = parse_block(idx, target_indent + 2)
                            sub_dict[k.strip()] = nested
                        while idx < len(lines):
                            k_indent, k_line = lines[idx]
                            if k_indent <= target_indent:
                                break
                            if ":" in k_line and not k_line.startswith("- "):
                                kk, vv = k_line.split(":", 1)
                                vv = vv.strip()
                                idx += 1
                                if vv:
                                    sub_dict[kk.strip()] = parse_scalar(vv)
                                else:
                                    nested, idx = parse_block(idx, k_indent + 1)
                                    sub_dict[kk.strip()] = nested
                            else:
                                break
                        res_list.append(sub_dict)
                    else:
                        res_list.append(parse_scalar(item_text))
                else:
                    break
            return res_list, idx
        else:
            res_dict = {}
            while idx < len(lines):
                c_indent, c_line = lines[idx]
                if c_indent < min_indent:
                    break
                if c_indent == target_indent:
                    if ":" not in c_line:
                        idx += 1
                        continue
                    k, v = c_line.split(":", 1)
                    k = k.strip()
                    v = v.strip()
                    idx += 1
                    if v:
                        res_dict[k] = parse_scalar(v)
                    else:
                        nested, idx = parse_block(idx, target_indent + 1)
                        res_dict[k] = nested
                else:
                    break
            return res_dict, idx

    res, _ = parse_block(0, 0)
    return res

def load_yaml(file_path):
    with open(file_path, "r", encoding="utf-8") as f:
        content = f.read()
    if yaml:
        return yaml.safe_load(content)
    return parse_simple_yaml(content)

def deep_merge(base, override):
    result = dict(base)
    for k, v in override.items():
        if k in result and isinstance(result[k], dict) and isinstance(v, dict):
            result[k] = deep_merge(result[k], v)
        else:
            result[k] = v
    return result

def validate_schema(data, schema, path=""):
    errors = []

    # Check required fields
    for req in schema.get("required", []):
        if req not in data:
            errors.append(f"Missing required field: {path + '.' if path else ''}{req}")

    # Check properties
    props = schema.get("properties", {})
    for key, val in data.items():
        if key not in props:
            continue
        field_schema = props[key]
        field_path = f"{path}.{key}" if path else key
        expected_type = field_schema.get("type")

        if expected_type == "object":
            if not isinstance(val, dict):
                errors.append(f"{field_path}: expected object, got {type(val).__name__}")
            else:
                errors.extend(validate_schema(val, field_schema, field_path))
        elif expected_type == "integer":
            if not isinstance(val, int) or isinstance(val, bool):
                errors.append(f"{field_path}: expected integer, got {type(val).__name__}")
            else:
                if "minimum" in field_schema and val < field_schema["minimum"]:
                    errors.append(f"{field_path}: value {val} < minimum {field_schema['minimum']}")
        elif expected_type == "string":
            if not isinstance(val, str):
                errors.append(f"{field_path}: expected string, got {type(val).__name__}")
            else:
                if "enum" in field_schema and val not in field_schema["enum"]:
                    errors.append(f"{field_path}: value '{val}' not in allowed enum {field_schema['enum']}")
                if "pattern" in field_schema and not re.match(field_schema["pattern"], val):
                    errors.append(f"{field_path}: value '{val}' does not match pattern {field_schema['pattern']}")
        elif expected_type == "boolean":
            if not isinstance(val, bool):
                errors.append(f"{field_path}: expected boolean, got {type(val).__name__}")

    return errors

def run_tests():
    base_dir = os.path.dirname(os.path.abspath(__file__))
    chart_dir = os.path.join(base_dir, "helm", "qubesight")
    schema_path = os.path.join(chart_dir, "values.schema.json")
    values_path = os.path.join(chart_dir, "values.yaml")

    print("[1] Loading values.schema.json and values.yaml...")
    with open(schema_path, "r", encoding="utf-8") as f:
        schema = json.load(f)
    values = load_yaml(values_path)

    # Test 1: Default values validation
    print("[2] Validating default values against schema...")
    errs = validate_schema(values, schema)
    if errs:
        print("FAIL: Default values schema errors:", errs)
        sys.exit(1)
    print("    OK: Default values valid")

    # Test 2: Direct installation check (no marketplace credential needed)
    print("[3] Checking direct on-premise installation mode...")
    if values["marketplace"]["enabled"] != False or values["marketplace"]["provider"] != "none":
        print("FAIL: Direct install should default to marketplace.enabled=false and provider=none")
        sys.exit(1)
    print("    OK: Direct installation does not require marketplace credentials")

    # Test 3: Unconstrained customer storage (no hardcoded TB cap)
    print("[4] Testing custom customer overrides (e.g. 50Ti, 100Ti storage)...")
    for custom_size in ["500Gi", "2Ti", "10Ti", "50Ti", "100Ti", "500Ti"]:
        merged = deep_merge(values, {"clickhouse": {"storage": {"size": custom_size}}})
        errs = validate_schema(merged, schema)
        if errs:
            print(f"FAIL: Storage size {custom_size} rejected:", errs)
            sys.exit(1)
    print("    OK: Arbitrary customer storage scales without artificial TB ceiling")

    # Test 4: Cloud marketplace profiles (AWS, Azure, GCP)
    for provider in ["aws", "azure", "gcp"]:
        profile_path = os.path.join(base_dir, "marketplace", provider, f"values-{provider}.yaml")
        print(f"[5] Validating {provider.upper()} profile ({profile_path})...")
        profile = load_yaml(profile_path)
        merged = deep_merge(values, profile)
        errs = validate_schema(merged, schema)
        if errs:
            print(f"FAIL: {provider} profile validation failed:", errs)
            sys.exit(1)
        print(f"    OK: {provider.upper()} profile valid")

    # Test 5: Negative tests (invalid combinations must fail)
    print("[6] Testing invalid combinations (negative tests)...")
    invalid_cases = [
        ({"controlPlane": {"replicaCount": 0}}, "replicaCount"),
        ({"clickhouse": {"retention": {"days": 0}}}, "retention.days"),
        ({"marketplace": {"provider": "invalid_cloud"}}, "marketplace.provider"),
        ({"clickhouse": {"storage": {"size": "500Invalid"}}}, "storage.size pattern"),
    ]
    for override, expected_err in invalid_cases:
        merged = deep_merge(values, override)
        errs = validate_schema(merged, schema)
        if not errs:
            print(f"FAIL: Invalid override {override} was expected to fail validation!")
            sys.exit(1)
        print(f"    OK: Rejected invalid configuration ({expected_err}): {errs[0]}")

    print("\nSUCCESS: All MKT-01 configuration tests passed cleanly.")

if __name__ == "__main__":
    run_tests()
