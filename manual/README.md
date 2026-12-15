# manual/

Hand-curated prices for sources with no API or scrape path (`method: manual` in `sources/sources.yaml`).

- One file per source: `manual/<source id>.json`, holding one `CloudOfferFile` or `HardwarePriceFile` (see `schema/`).
- Hardware records set `source_url` and `as_of` (a fixed `YYYY-MM-DD` chosen by the pull request author).
- Files change only through reviewed pull requests. The collect run validates them with the same schema and guards as collected data.
