# ebook_sync

Planning repository for a laptop app that sends DRM-free `.epub`, `.txt` and `.mobi` books to a
Kobo Libra 2 over Wi-Fi, and updates them in place, on stock firmware. After a one-time USB setup,
no cable is needed.

**Status:** design only. No application code yet.

| Document | What it covers |
|---|---|
| [`docs/PRODUCT_PLAN.md`](docs/PRODUCT_PLAN.md) | Product and software plan: scope, UX, architecture choice, format pipeline, over-the-air update protocol, failure modes, security, milestones with hardware acceptance tests, and the firmware questions to answer before coding |
| [`docs/schemas/`](docs/schemas/) | JSON Schemas (2020-12) for the library manifest and the book revision record, with shared definitions |
| [`docs/schemas/examples/`](docs/schemas/examples/) | Example manifest and revision record that validate against the schemas |
| [`docs/schemas/check_schemas.py`](docs/schemas/check_schemas.py) | Validates the examples and checks that deliberately broken copies are rejected |

Check the schemas (needs `pip install "jsonschema>=4.18"`):

```sh
python3 docs/schemas/check_schemas.py
```

In short, the plan's MVP emulates the Kobo store's sync service on the local network. One USB
session points the Kobo's sync endpoint at the laptop. After that, the Kobo's own **Sync** button
delivers new and updated books under stable IDs, so file names never affect identity. Section 9 of
the plan lists the firmware behavior that must be verified on real hardware first.
