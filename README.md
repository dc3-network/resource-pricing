<p align="center">
  <a href="https://dc3.network" target="_blank">
    <img alt="DC3 Network" src="https://img1.wsimg.com/isteam/ip/78f97465-3662-471c-9e49-9488184d5f18/logo.png/:/rs=w:86,h:86,cg:true,m/cr=w:86,h:86/qt=q:95" />
  </a>
</p>

---

<div align="center">

![GitHub Release](https://img.shields.io/github/v/release/dc3-network/resource-pricing?style=for-the-badge)
![GitHub License](https://img.shields.io/github/license/dc3-network/resource-pricing?style=for-the-badge)

![GitHub go.mod Go version](https://img.shields.io/github/go-mod/go-version/dc3-network/resource-pricing?style=for-the-badge)

</div>

# resource-pricing

A public, versioned JSON dataset of **public list prices** for cloud compute (VMs, bare metal, GPU instances, container machines) and server hardware (CPUs, GPUs, servers). Prices are collected from each provider's public sources by scheduled GitHub Actions and served from GitHub Pages. There is no server and no database.

- Cloud prices are on-demand, Linux, shared-tenancy list prices: never account-specific or negotiated prices.
- Amounts are decimal strings in the source currency, excluding tax. There is no currency conversion.
- Every cloud price is per hour (`price.unit` is always `PRICE_UNIT_HOUR`): an instance's amount is its price per hour, a component's its price per unit per hour (e.g. per GiB of memory per hour). `price.monthly_cap`, when set, is the most charged in a month. A plan a provider prices only per month, without a documented hours-per-month, is left out rather than converted.
- Sizes use one unit at every provider: `resources.memory_gib` (instance memory) is in GiB (2^30 bytes); `resources.storage_gb` (local instance storage) and `resources.gpu.vram_gb` (memory per GPU, or of a partition) are in decimal GB (10^9 bytes), each converted exactly from the unit its source states it in, so an "80 GiB" GPU has `vram_gb` 85.89934592 and an "80 GB" one 80 (see [Units](#units)).
- `provider` and `region` use the same identifiers as the DC3 Latency Atlas, so the two datasets join on `provider:region`.

## Data

Base URL: `https://dc3-network.github.io/resource-pricing/`

| Path | Content |
|---|---|
| `/v1/index.json` | Manifest: every published data file, changes files included, with its record (or change) count, size, SHA-256 and schema |
| `/v1/status.json` | Health of every source |
| `/v1/cloud/<provider>/<region>.json` | One `CloudOfferFile` per provider and region |
| `/v1/hardware/<vendor>.json` | One `HardwarePriceFile` per vendor |
| `/v1/changes/<yyyy>/<yyyy-mm-dd>.json` | Records added, removed or changed that UTC day; the last 90 days only |
| `/v1/schema/` | JSON Schema for every file |
| `/LICENSE` | Data licence (ODbL 1.0) |

```sh
curl -s https://dc3-network.github.io/resource-pricing/v1/cloud/linode/us-east.json | jq '.offers[] | {sku, amount: .price.amount}'
```

Every cloud record has a concrete region: a provider that prices an offer once for all regions has that price published in each region it sells in, marked `"attrs": {"price_scope": "global"}`. List a provider's regions from the `index.json` entries with its `provider`; each carries `region`.

| Provider | Region files | Records | Size |
|---|---|---|---|
| `aws` | 75 | 25,593 | 16 MB |
| `azure` | 82 | 81,653 | 45 MB |
| `digitalocean` | 16 | 2,996 | 2.4 MB |
| `fly` | 17 | 255 | 0.2 MB |
| `gcp` | 46 | 19,727 | 11 MB |
| `linode` | 33 | 1,430 | 0.9 MB |
| `vultr` | 36 | 3,146 | 2.1 MB |

Measured 2026-12-17. A full daily collection takes about a minute (63 s measured, 355 MB peak memory).

Regions published here that the DC3 Latency Atlas catalog does not list (compared 2026-12-17), so their records have no Atlas match:

| Provider | Regions |
|---|---|
| `aws` | GovCloud `us-gov-east-1`, `us-gov-west-1`; `sa-west-1` (Chile); 38 Local Zones, e.g. `us-east-1-atl-1`, `eu-central-1-ham-1` |
| `azure` | Government `usgovarizona`, `usgoviowa`, `usgovtexas`, `usgovvirginia`; AT&T edge zones `attatlanta1`, `attdallas1`, `attdetroit1`, `attnewyork1`; `eastus3`, `israelnorthwest`, `losangeles`, `luxembourg`, `malaysiasouth`, `perth`, `portland`, `saudiarabiaeast`, `sgxsingapore1`, `southcentralus2`, `southeastasia3`, `southwestus`, `taiwannorth`, `taiwannorthwest` |
| `gcp` | `europe-west5`, `us-east7`, `us-west8` |
| `vultr` | `cmh`, `mci`, `mxp`, `stl` |

Every DigitalOcean, fly.io and Linode region matches. The Atlas lists fly.io `bom`, which fly.io's region list no longer includes.

Pages serves every file with `Access-Control-Allow-Origin: *`, so browsers can fetch the data directly.

A changes file lists each record added, removed or changed that day with its old and new record. Like every data file it stays under 20 MB: a source whose changes would push it over is listed without the records (id, change type and `large_price_move` only), or, if even that does not fit, left out, and its `status.json` message says `changes_abridged` or `changes_omitted`.

The site publishes, and `index.json` lists, the changes files of the 90 UTC days ending on the day of the build (that day and the 89 before it), so the site stays within its 500 MB budget, which counts only what is published. Older changes files stay on the `data` branch, under `v1/changes/`.

Data files are byte-identical between runs when prices have not changed, so the history of the [`data` branch](https://github.com/dc3-network/resource-pricing/tree/data) is the price history.

## JSON Schema

Every published file is one top-level protobuf message of package `dc3.pricing.v1`, defined in [`proto/dc3/pricing/v1`](proto/dc3/pricing/v1). The Go types and the JSON Schema (draft 2020-12) are generated from those definitions and published at `/v1/schema/dc3.pricing.v1.<Message>.schema.json`; each entry of `index.json` names its schema in `schema`. Schemas reference each other by relative `$ref`, so load the whole `schema/` directory into any draft 2020-12 validator. The validator this repo runs after every deploy is independent of the Go code that writes the data and reads the published schema directly; it also checks each file against the size and SHA-256 in `index.json` and, given a directory, that every data file is listed there:

```sh
npm ci --prefix scripts/validate-schema
node scripts/validate-schema/validate.mjs --url https://dc3-network.github.io/resource-pricing/
```

`/v1` only ever changes additively (`buf breaking` runs in CI). A breaking change ships as `dc3.pricing.v2` under `/v2`, alongside `/v1`.

## Freshness

`index.json` carries `generated_at`. **Treat the data as stale when `generated_at` is more than 48 hours old.** Per-source health, including the last successful collection, is in `status.json`: a source that fails keeps its previous file and is marked `FAILED`, then `STALE` after three days. Each run carries this history forward from the published `status.json`; a run that cannot read it (anything but a 404, after retries) fails without publishing rather than reset it.

A run also fails a source, keeping its previous files, when it would lose coverage: when the source's records fall by more than 30%, or when any of its region (or vendor) files that held at least 10 records is removed or loses more than 30% of them. Files under 10 records are exempt from the per-file check, since a few offers coming and going swing them past 30%. `status.json` then says `guard record_count_drop`, followed by the number of files when files lost coverage (`guard record_count_drop 2 files`). When a provider really did retire a region or shrink a file, a maintainer runs `collect-daily` by hand with `accept_drop` set to the source ids (comma-separated; `go tool mage collect:all` reads `ACCEPT_DROP`, the CLI `-accept-drop`): that run skips both checks for those sources and, when it accepts a drop, says `drop accepted` in their message.

## Sources

The source registry is [`sources/sources.yaml`](sources/sources.yaml); current health is at [`/v1/status.json`](https://dc3-network.github.io/resource-pricing/v1/status.json) and on the [index page](https://dc3-network.github.io/resource-pricing/).

| Source | Provider | Method | Endpoint |
|---|---|---|---|
| `aws` | Amazon EC2 | Scrape | The [on-demand pricing page](https://aws.amazon.com/ec2/pricing/on-demand/)'s per-location JSON (Linux, shared tenancy, local instance storage), regions and Local Zones; GPUs from the EC2 instance-type documentation, the AWS Batch and Deep Learning AMI guides |
| `azure` | Microsoft Azure | API | `GET https://prices.azure.com/api/retail/prices`, Linux on-demand virtual machine meters |
| `digitalocean` | DigitalOcean | API, Scrape | The [Product Catalog API](https://docs.digitalocean.com/reference/api/reference/product-catalog-public-preview/) (public preview, unauthenticated), `GET /v2/catalog/product-groups/droplets/skus` and `.../gpu-droplet-standard/skus`: CPU sizes at the rate per second times 3600, exactly, so with more places than the pricing page's rounded hourly price (0.00892857142872 against 0.00893), and GPU sizes at the monthly cap over 744 hours (the catalog's GPU rates are rounded); for sizes the catalog lacks (v5 configurations, which it gives no size slug, and a few others) the [Droplet](https://www.digitalocean.com/pricing/droplets) and [GPU Droplet](https://www.digitalocean.com/pricing/gpu-droplets) pricing pages, priced per hour. `attrs.price_source` names each record's source. Regions from the [regional availability](https://docs.digitalocean.com/platform/regional-availability/) docs |
| `fly` | fly.io | Scrape | [`fly.io/pricing.md`](https://fly.io/pricing.md) (Ashburn prices times region multipliers; additional RAM per GB-hour at the rate per second of the [pricing docs](https://docs.fly.io/about/pricing) times 3600, as the page states it per month only), [`docs.fly.io/reference/regions.md`](https://docs.fly.io/reference/regions.md) |
| `gcp` | Google Compute Engine | Scrape | The [Compute Engine pricing pages](https://cloud.google.com/products/compute/pricing), which embed every region's on-demand prices (the A series GPU table, a2/a3/a4, only us-central1); GPU memory from the [GPU machine types documentation](https://docs.cloud.google.com/compute/docs/gpus.md.txt) |
| `linode` | Linode (Akamai Cloud) | API | `GET /v4/linode/types`, `GET /v4/regions/availability` |
| `vultr` | Vultr | API | `GET /v2/plans`, `GET /v2/plans-metal` (unauthenticated) |

A source with `enabled: false` is not collected: like a failing source it keeps its last files, and `status.json` marks it `DISABLED`. The files of a source marked `redistribute: no`, or removed from `sources.yaml`, are deleted by the next run, and `validate:data` and `site:build` reject any provider or vendor file that no source in `sources.yaml` publishes.

No source needs credentials. The scraped sources read data their providers' own pricing pages load, which is undocumented: each collector checks the page against floors measured from today's data (sizes, regions, coverage, and cross-checks where the page repeats a figure) and fails with `format_changed`, keeping the previous files, rather than publish a partial dataset.

Every instance record carries `resources` (vCPUs, memory and, for GPU instances, the GPU): an offer whose specs cannot be found is left out. Azure's price API has no specs, so they come from Microsoft's public VM size documentation ([MicrosoftDocs/azure-compute-docs](https://github.com/MicrosoftDocs/azure-compute-docs), CC BY 4.0), with constrained-vCPU and promotional sizes derived from their base size and the Azure pricing calculator's public data for sizes the documentation lacks. About 4% of priced Azure sizes are in neither and are not published. The collector fails with `format_changed`, keeping the previous files, if either source yields implausibly few sizes or fewer than 90% of priced offers resolve. A size given a partition of a GPU has `gpu.fraction` instead of `gpu.count`. `gpu.model` names a GPU the same way for every provider: the model as its vendor numbers it (`H100`, `A10G`, `MI300X`, `RTX 4000 Ada`, `RTX PRO 6000`, `Quadro RTX 6000`), without vendor, product line (Tesla, Instinct, Radeon PRO), marketing words (Tensor Core, Server Edition), an architecture beside a model number (Blackwell), form factor (SXM, PCIe, NVL) or memory size, which is `gpu.vram_gb`. GPU families (NC, ND, NG, NV) are classed `RESOURCE_CLASS_GPU`. The documentation is read at the head commit of main with two GitHub API requests, the pages themselves from raw.githubusercontent.com. A full Azure collection is about 90 price pages, fetched while the specs are read: 62 s measured, about 5 minutes when the API throttles (HTTP 429) and the client backs off.

### Units

`storage_gb` and `vram_gb` are converted from each figure's stated unit with exact decimal arithmetic (GiB × 1.073741824, MiB × 0.001048576, TiB × 1,099.511627776, TB × 1,000, GB as is); a per-GPU share of a total that is not a terminating decimal is rounded to the byte. GPU memory follows each source's own label, so one GPU can differ between providers that label it differently (AWS's "80 GiB" H100 is 85.89934592 GB, Azure's "80GB" H100 is 80).

| Source | `storage_gb` from | `vram_gb` from |
|---|---|---|
| `aws` | Price List storage, GB ("2 x 900 GB NVMe SSD"; the unit is often omitted, and the instance type documentation states the same volumes in GB) | Instance type documentation, GiB ("640 GiB (8 x 80 GiB)"), except the Rubin's GB ("2,016 GB (8 x 252 GB)"); AWS Batch guide, GiB and TiB; the G7 product page, GB |
| `azure` | none | Accelerator tables, GB ("Accelerator-Memory (GB)"); specs includes, GB ("(80GB)") except the GB200's GiB ("(192 GiB)"); pricing calculator, GB ("80GB") |
| `digitalocean` | Catalog `disk_gb`, whose unit is `GIB`; pricing pages, GiB ("50 GiB") | Catalog `gpu_vram_gb`, unit `GIB`; GPU pricing page, GB ("GPU Memory 80 GB") |
| `fly` | none | none |
| `gcp` | Pricing pages' Local SSD, GiB ("375 GiB", "SSD: 3000 GiB") | GPU documentation, GB ("GPU memory (GB HBM3)"); pricing pages' GPU tables, GB ("24 GB GDDR6") |
| `linode` | Types API `disk`, MB, which is binary (MiB): its "Linode 4 GB" plan has memory 4096 and disk 81920, the "80 GB" of storage Akamai lists | [Akamai's GPU documentation](https://techdocs.akamai.com/cloud-computing/docs/gpu-compute-instances), GB ("20 GB GDDR6") |
| `vultr` | Plans API `disk` (times `disk_count`), GB | Plans API `gpu_vram_gb`, GB; the archived pricing page's "GPU RAM", GB |

## Licences

- Code: [AGPL-3.0-or-later](LICENSE).
- Data: [Open Database License (ODbL) 1.0](licenses/ODbL-1.0.txt), also published at the site root and the root of the `data` branch.
- Attribution: **"DC3 Network Inc."**
- Azure instance specs are derived from [Microsoft's Azure virtual machine size documentation](https://learn.microsoft.com/azure/virtual-machines/sizes/overview), © Microsoft, licensed under [CC BY 4.0](https://creativecommons.org/licenses/by/4.0/).
- AWS GPU details are derived from the [Amazon EC2 instance types guide](https://docs.aws.amazon.com/ec2/latest/instancetypes/), the [AWS Batch user guide](https://docs.aws.amazon.com/batch/latest/userguide/gpu-jobs.html) and the [AWS Deep Learning AMI developer guide](https://docs.aws.amazon.com/dlami/latest/devguide/gpu.html), © Amazon Web Services, licensed under [CC BY-SA 4.0](https://creativecommons.org/licenses/by-sa/4.0/).
- GCP GPU memory is derived from [Google Cloud's GPU machine types documentation](https://cloud.google.com/compute/docs/gpus), © Google, licensed under [CC BY 4.0](https://creativecommons.org/licenses/by/4.0/).

## Adding a collector

1. Add the source to [`sources/sources.yaml`](sources/sources.yaml).
2. Create `pkg/collector/<source>/`: implement `collector.Collector`, call `collector.Register` in `init`, and import the package from [`pkg/collector/all`](pkg/collector/all/all.go). Keep provider response structs private to the package; emit only `dc3.pricing.v1` messages, with amounts as decimal strings and ids that never depend on response order or fetch time. A record in region `global` is rejected: for a provider that publishes global prices, fetch its region (or availability) list and pass both to `collector.ExpandGlobal`.
3. Make every request through the shared `collector.HTTPClient`. Never put a URL, header or upstream body into an error. Up to eight collectors run at once, each for at most 10 minutes, and share the client's per-host rate limits, so keep per-run state inside `Collect`.
4. Record fixtures with `go tool mage fixtures:record <source>` (each file must stay under 1 MB) and add a fixture test in the package that builds its client with `collector.NewReplayClient`. Tests never touch the network. Recording and replay stop after `collector.FixturePages` pages of each listing, so a paginating collector must end its loop when `client.PageCapReached(page)` is true.
5. Run `go tool mage all`.

If the collector needs a secret, list it under `required_env`; without it the source is skipped (`SKIPPED_NO_CREDENTIALS`) and the run still succeeds. Maintainers add the secret to the `collect` environment.

To change the data contract, edit `proto/`, run `go tool mage proto:generate` and commit the regenerated `pkg/model` and `schema/`. Never edit either by hand.

## Contributing

Contributions need a signed Contributor License Agreement before a pull request can merge. See [CONTRIBUTING.md](CONTRIBUTING.md) and [CLA.md](CLA.md).
