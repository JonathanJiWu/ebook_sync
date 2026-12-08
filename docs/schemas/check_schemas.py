"""Check the ebook_sync JSON Schemas against their examples.

Usage:  python3 docs/schemas/check_schemas.py      (needs: pip install "jsonschema>=4.18")

1. Every schema must be a valid JSON Schema 2020-12 document.
2. Every example in examples/ must validate.
3. A set of deliberately broken copies of the examples must each FAIL validation.
   They cover the cross-field rules the sync protocol relies on (see PRODUCT_PLAN.md
   sections 5.11 and 5.12), so a schema edit that silently drops a rule is caught.
Exit status is 0 only if all three hold.
"""
import copy
import json
import pathlib
import sys

from jsonschema import Draft202012Validator, FormatChecker
from referencing import Registry, Resource

HERE = pathlib.Path(__file__).resolve().parent
NAMES = ["common", "library-manifest", "book-revision"]

schemas, registry = {}, Registry()
for name in NAMES:
    schema = json.loads((HERE / f"{name}.schema.json").read_text(encoding="utf-8"))
    Draft202012Validator.check_schema(schema)
    schemas[name] = schema
    registry = registry.with_resource(schema["$id"], Resource.from_contents(schema))


def errors(name, instance):
    validator = Draft202012Validator(schemas[name], registry=registry, format_checker=FormatChecker())
    return list(validator.iter_errors(instance))


manifest = json.loads((HERE / "examples/library-manifest.delta.example.json").read_text(encoding="utf-8"))
revision = json.loads((HERE / "examples/book-revision.example.json").read_text(encoding="utf-8"))
ok = True

for name, instance in [("library-manifest", manifest), ("book-revision", revision)]:
    errs = errors(name, instance)
    ok &= not errs
    print(f"[{'PASS' if not errs else 'FAIL'}] example validates: {name}")
    for e in errs:
        print("      ", "/".join(map(str, e.path)), "-", e.message[:160])


def broken(name, label, base, mutate):
    instance = copy.deepcopy(base)
    mutate(instance)
    return name, label, instance


def setter(*path_and_value):
    *path, key, value = path_and_value

    def mutate(obj):
        for p in path:
            obj = obj[p]
        obj[key] = value
    return mutate


BOOK_A = manifest["entries"][1]["book_id"]
negative = [
    broken("library-manifest", "merged_duplicate tombstone without merged_into", manifest,
           setter("entries", 3, "merged_into", None)),
    broken("library-manifest", "non-merge tombstone with merged_into", manifest,
           setter("entries", 0, "merged_into", BOOK_A)),
    broken("library-manifest", "full manifest with since_seq != 0", manifest, setter("kind", "full")),
    broken("library-manifest", "has_more without next_cursor", manifest, setter("has_more", True)),
    broken("library-manifest", "deliver policy with a hold_reason", manifest,
           setter("entries", 1, "delivery", "hold_reason", "x")),
    broken("library-manifest", "hold policy without a hold_reason", manifest,
           setter("entries", 2, "delivery", "hold_reason", None)),
    broken("library-manifest", "kepub artifact with the Adobe renderer", manifest,
           setter("entries", 1, "artifact", "renderer", "adobe_rmsdk")),
    broken("library-manifest", "malformed download_path", manifest,
           setter("entries", 1, "download_path", "/dl/x/3/abc.kepub.epub")),
    broken("library-manifest", "upper-case book_id", manifest,
           setter("entries", 1, "book_id", BOOK_A.upper())),
    broken("book-revision", "rev 1 with a parent_rev and a diff", revision, setter("rev", 1)),
    broken("book-revision", "rollback kind without rollback_of_rev", revision,
           setter("change_kinds", ["rollback"])),
    broken("book-revision", "rollback_of_rev without the rollback kind", revision,
           setter("rollback_of_rev", 2)),
    broken("book-revision", "published revision that failed validation", revision,
           setter("validation", "status", "fail")),
    broken("book-revision", "content change without an artifact rebuild", revision,
           setter("artifact_rebuilt", False)),
    broken("book-revision", "DRM-protected source", revision, setter("source", "drm", "adobe_adept")),
    broken("book-revision", "'initial' kind on rev > 1", revision,
           setter("change_kinds", ["initial", "content"])),
    broken("book-revision", "non-UTC timestamp", revision,
           setter("created_at", "2026-12-08T17:42:09+01:00")),
]

for name, label, instance in negative:
    rejected = bool(errors(name, instance))
    ok &= rejected
    print(f"[{'PASS' if rejected else 'FAIL'}] rejects: {label}")

print("ALL CHECKS PASSED" if ok else "SOME CHECKS FAILED")
sys.exit(0 if ok else 1)
