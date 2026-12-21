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

A public, versioned JSON dataset of **public list prices** for cloud compute (VMs, bare metal, GPU instances, container machines) and server hardware (CPUs, GPUs, servers, SSDs). Prices are collected from each provider's public sources by scheduled GitHub Actions and served from GitHub Pages. There is no server and no database.

- Cloud prices are on-demand, Linux, shared-tenancy list prices: never account-specific or negotiated prices.
- Amounts are decimal strings in the source currency, excluding tax. There is no currency conversion.
- Every cloud price is per hour (`price.unit` is always `PRICE_UNIT_HOUR`): an instance's amount is its price per hour, a component's its price per unit per hour (e.g. per GiB of memory per hour). `price.monthly_cap`, when set, is the most charged in a month. A plan a provider prices only per month, without a documented hours-per-month, is left out rather than converted.
- Sizes use one unit at every provider: `resources.memory_gib` (instance memory) is in GiB (2^30 bytes); `resources.storage_gb` (local instance storage) and `resources.gpu.vram_gb` (memory per GPU, or of a partition) are in decimal GB (10^9 bytes), each converted exactly from the unit its source states it in, taken literally (MB is 10^6 bytes, MiB 2^20), so an "80 GiB" GPU has `vram_gb` 85.89934592 and an "80 GB" one 80, and 4096 MB of memory is `memory_gib` 3.814697265625 (see [Units](#units)).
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
| `cherry` | 7 | 288 | 0.2 MB |
| `digitalocean` | 16 | 2,996 | 2.4 MB |
| `fly` | 17 | 255 | 0.2 MB |
| `gcp` | 46 | 19,727 | 11 MB |
| `hetzner` | 6 | 79 | 0.06 MB |
| `latitude` | 26 | 261 | 0.2 MB |
| `linode` | 33 | 1,430 | 0.9 MB |
| `oci` | 45 | 3,465 | 2.3 MB |
| `ovh` | 55 | 1,144 | 0.8 MB |
| `scaleway` | 12 | 1,009 | 0.7 MB |
| `upcloud` | 16 | 2,416 | 1.6 MB |
| `vultr` | 36 | 3,146 | 2.1 MB |

Measured 2026-12-17. A full daily collection takes about a minute (63 s measured, 355 MB peak memory).

| Vendor | Source | Records | Size |
|---|---|---|---|
| `amd` | `amd-epyc` | 185 | 0.1 MB |
| `intel` | `intel-ark` | 603 | 0.3 MB |
| `samsung` | `samsung` | 31 | 0.01 MB |
| `sandisk` | `sandisk` | 63 | 0.04 MB |

Measured 2026-12-20; `intel-ark` takes about 30 s (43 requests, 96 MB of uncompressed HTML read as a stream), `samsung` about 6 s (9 requests), `sandisk` about 5 s (17 requests).

Regions published here that the DC3 Latency Atlas catalog does not list (compared 2026-12-17), so their records have no Atlas match:

| Provider | Regions |
|---|---|
| `aws` | GovCloud `us-gov-east-1`, `us-gov-west-1`; `sa-west-1` (Chile); 38 Local Zones, e.g. `us-east-1-atl-1`, `eu-central-1-ham-1` |
| `azure` | Government `usgovarizona`, `usgoviowa`, `usgovtexas`, `usgovvirginia`; AT&T edge zones `attatlanta1`, `attdallas1`, `attdetroit1`, `attnewyork1`; `eastus3`, `israelnorthwest`, `losangeles`, `luxembourg`, `malaysiasouth`, `perth`, `portland`, `saudiarabiaeast`, `sgxsingapore1`, `southcentralus2`, `southeastasia3`, `southwestus`, `taiwannorth`, `taiwannorthwest` |
| `cherry` | Every region, as the API's slug lowercased: the Atlas spells them in mixed case (`LT-Siauliai` is `lt-siauliai`) |
| `gcp` | `europe-west5`, `us-east7`, `us-west8` |
| `ovh` | 33 Local Zones, which OVHcloud names with an `-a` suffix the Atlas drops (`eu-west-lz-bru-a` is the Atlas's `eu-west-lz-bru`); `bhs1`, `bhs3`, `gra1`, `gra3` |
| `scaleway` | `it-mil-2`, `it-mil-3` |
| `upcloud` | `se-pit1` (Piteå) |
| `vultr` | `cmh`, `mci`, `mxp`, `stl` |

Every DigitalOcean, fly.io, Hetzner, Latitude.sh, Linode and OCI region matches. The Atlas lists fly.io `bom`, which fly.io's region list no longer includes; Latitude.sh `mel`, which no Latitude.sh plan lists; and OVHcloud `af-central-lz-abj`, `ap-southeast-syd-2`, `ca-east-tor` and `eu-south-lz-mil`, where OVHcloud's pricing pages list no instance (Toronto has Object Storage only).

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

Previous files are kept only while they still pass the checks `validate:data` runs. A source whose files a run does not replace (it failed, is disabled, lacks credentials, or was not selected by `--source`) has them checked against the current schema and guards; files written before a breaking schema change fail them. If any of its files fails, all of the source's files are removed, not only the failing ones: a provider missing some regions would pass for complete, and its next successful run would report the records of the removed files as added. The source keeps its state, its `records` becomes 0 and its message gains `previous files removed: invalid under current schema` (`http_status 404; previous files removed: invalid under current schema`); the run publishes the other sources as usual. The removal is not a price change, so the day's changes file records nothing for it, and the source's next successful run, which finds no previous files, is a first import and records no changes either. A changes file that no longer validates is rewritten abridged, its changes without their old and new records (id, change type and `large_price_move` still say what changed that day), or removed if even that does not validate.

## Notifications

Problems are reported in a single GitHub issue, [*Heartbeat: collector health needs attention*](https://github.com/dc3-network/resource-pricing/issues?q=is%3Aissue+%22Heartbeat%3A+collector+health+needs+attention%22); watch the repository (or that issue) to be notified. A problem is a source that is `FAILED` or `STALE` in `status.json`, a `collect-daily` job that ended in anything but success (a job skipped because an earlier one failed is not reported again), or a collect workflow that GitHub disabled for inactivity.

The `heartbeat` job runs at the end of every `collect-daily` run, whether or not the run succeeded, and reads the `status.json` that run wrote (the published one when the run wrote none). It opens the issue when there are problems and none is open, listing them with links to the run and to `status.json`. While it is open, it comments only when the set of problems changes, so the same problems do not post every day, and once no problems remain it comments that all sources are healthy and closes the issue. The [`heartbeat`](.github/workflows/heartbeat.yml) workflow repeats the check every Monday as a backstop, since a disabled `collect-daily` cannot report; it sees no job results, so it keeps the job failures last reported until the next `collect-daily` run.

A source failed by `guard record_count_drop` carries a hint in the issue: if the drop is expected, run `collect-daily` from the Actions tab (*Run workflow*) with `accept_drop` set to that source id, as described under [Freshness](#freshness). That run's heartbeat closes the issue when nothing else is wrong.

## Sources

The source registry is [`sources/sources.yaml`](sources/sources.yaml); current health is at [`/v1/status.json`](https://dc3-network.github.io/resource-pricing/v1/status.json) and on the [index page](https://dc3-network.github.io/resource-pricing/).

| Source | Provider | Method | Endpoint |
|---|---|---|---|
| `amd-epyc` | AMD EPYC processors | Scrape | AMD's [server processor specifications](https://www.amd.com/en/products/specifications/server-processor.html) page, which embeds every server processor it lists as JSON (one request): every EPYC with its "1kU Pricing" (USD, the price per unit at 1,000 units, published as `LIST_PRICE_TYPE_LIST`), tray OPN and specs. www.amd.com refuses a User-Agent that carries a URL, so the collector's names none |
| `aws` | Amazon EC2 | Scrape | The [on-demand pricing page](https://aws.amazon.com/ec2/pricing/on-demand/)'s per-location JSON (Linux, shared tenancy, local instance storage), regions and Local Zones; GPUs from the EC2 instance-type documentation, the AWS Batch and Deep Learning AMI guides |
| `azure` | Microsoft Azure | API | `GET https://prices.azure.com/api/retail/prices`, Linux on-demand virtual machine meters |
| `cherry` | Cherry Servers | API | `GET https://api.cherryservers.com/v1/plans?currency=EUR` (unauthenticated), bare metal and virtual plans at the hourly price, per region listed |
| `digitalocean` | DigitalOcean | API, Scrape | The [Product Catalog API](https://docs.digitalocean.com/reference/api/reference/product-catalog-public-preview/) (public preview, unauthenticated), `GET /v2/catalog/product-groups/droplets/skus` and `.../gpu-droplet-standard/skus`: CPU sizes at the rate per second times 3600, exactly, so with more places than the pricing page's rounded hourly price (0.00892857142872 against 0.00893), and GPU sizes at the monthly cap over 744 hours (the catalog's GPU rates are rounded); for sizes the catalog lacks (v5 configurations, which it gives no size slug, and a few others) the [Droplet](https://www.digitalocean.com/pricing/droplets) and [GPU Droplet](https://www.digitalocean.com/pricing/gpu-droplets) pricing pages, priced per hour. `attrs.price_source` names each record's source. Regions from the [regional availability](https://docs.digitalocean.com/platform/regional-availability/) docs |
| `fly` | fly.io | Scrape | [`fly.io/pricing.md`](https://fly.io/pricing.md) (Ashburn prices times region multipliers; additional RAM per GB-hour at the rate per second of the [pricing docs](https://docs.fly.io/about/pricing) times 3600, as the page states it per month only), [`docs.fly.io/reference/regions.md`](https://docs.fly.io/reference/regions.md) |
| `gcp` | Google Compute Engine | Scrape | The [Compute Engine pricing pages](https://cloud.google.com/products/compute/pricing), which embed every region's on-demand prices (the A series GPU table, a2/a3/a4, only us-central1); GPU memory from the [GPU machine types documentation](https://docs.cloud.google.com/compute/docs/gpus.md.txt) |
| `hetzner` | Hetzner Cloud | Scrape | The [cloud server category pages](https://www.hetzner.com/cloud/) (server types, specs and the locations each is sold in) and the price list they load, `live_data_prices.json` (hourly and monthly prices per location, net of VAT, in EUR). The pages' prices include the primary IPv4; records price the server alone, as the Cloud API does |
| `intel-ark` | Intel (hardware) | Scrape | [ARK](https://www.intel.com/content/www/us/en/ark.html): the Xeon series pages its home page links (products), the Recommended Customer Price endpoint its compare page loads, `/libs/apps/intel/support/ark/recommendedCustomerPrice` (100 products a request; a range, the boxed and tray parts' prices, is `amount` to `amount_max`), and the compare page (specs, 100 products a request). Every Xeon processor ARK gives an RCP, in USD; others are left out. ARK's RCP footnote states no purchase quantity, so `quantity_basis` is unset, and neither page states an ordering code, so there is no `mpn` |
| `latitude` | Latitude.sh | Scrape | The [pricing page](https://www.latitude.sh/pricing)'s embedded bare metal plans, which are the [`GET /plans`](https://www.latitude.sh/docs/api-reference/get-plans) response (the API itself needs a key): hourly prices per country, published in each location (site) the plan lists there, in stock or not. The page states CPU cores only, so `vcpu` is cores times two threads, as every CPU it lists is an AMD EPYC; a plan with another CPU is left out |
| `linode` | Linode (Akamai Cloud) | API | `GET /v4/linode/types`, `GET /v4/regions/availability` |
| `oci` | Oracle Cloud Infrastructure | API, Scrape | `GET https://apexapps.oracle.com/pls/apex/cetools/api/v1/products/?currencyCode=USD` (unauthenticated; the prices the [price list](https://www.oracle.com/cloud/price-list/) shows), the same in every region: series priced per OCPU and per GB of memory as per-vCPU, per-GiB and, for Dense I/O, per-GiB local NVMe `COMPONENT` records (sku the shape family, `Standard.E4`); fixed shapes priced per OCPU alone (X7, E2, B1, HPC E5) and GPU shapes (the GPU price times the GPU count, parts from the price list's GPU table) as instances. Specs from the [compute shapes documentation](https://docs.oracle.com/en-us/iaas/Content/Compute/References/computeshapes.htm), regions from the [regions documentation](https://docs.oracle.com/en-us/iaas/Content/General/Concepts/regions.htm) |
| `ovh` | OVHcloud Public Cloud | API, Scrape | The order catalog `GET /1.0/order/catalog/public/cloud` (unauthenticated; prices in micro-cents, hourly "consumption" pricings only) of OVH SAS (`ovhSubsidiary=FR`, EUR) for every region outside the US and of OVH US (`api.us.ovhcloud.com`, `ovhSubsidiary=US`, USD) for the US regions, which only OVH US sells; regions per flavor and price from the product catalog embedded in each subsidiary's pricing page ([FR](https://www.ovhcloud.com/fr/public-cloud/prices/), [US](https://us.ovhcloud.com/public-cloud/prices/)), as the catalog lists none |
| `samsung` | Samsung internal SSDs | Scrape | The US store's [memory sitemap](https://www.samsung.com/us/memory-sitemap.xml) and the product pages it lists under `/us/memory-storage/nvme-ssd/` and `/us/memory-storage/sata-ssd/`: every internal SSD, SATA and NVMe (portable SSDs, memory cards and USB drives are left out). Each page embeds every SKU of its family, so a page is read only for a SKU no page read yet embeds (9 requests). The price is the SKU's `msrpPrice`, which the page labels "Comp. Value" and defines as the Comparable Value, "also referred to as the Manufacturer's Suggested Retail Price, or MSRP" (`LIST_PRICE_TYPE_MSRP`, `quantity_basis` 1, USD), never the store's selling price; a SKU without one is left out. `mpn` is Samsung's model code (`MZ-V9P2T0B/AM`) |
| `sandisk` | SanDisk (hardware) | API | The SAP Commerce API SanDisk's US store loads, `api.sandisk.com/wdwebservices/v2/us` (unauthenticated): the product search of the store's Internal Drives category (`cat_internal`), the families also in its Solid State (SSD) category that the search prices, then `GET /products/{family}` for each one's part numbers (about 17 requests). Every internal SSD part number with a price, at its regular price (`priceData`, which the product page strikes through next to a sale price; the sale price is never read), USD, `quantity_basis` 1, `LIST_PRICE_TYPE_LIST`; the part number is the `mpn`. Data center SSDs and the WD-branded families are listed unpriced, and Outlet and Recertified parts are left out |
| `scaleway` | Scaleway | API | The [Product Catalog API](https://www.scaleway.com/en/developers/api/product-catalog/public-catalog/) (v2alpha1, unauthenticated), `GET /product-catalog/v2alpha1/public-catalog/products`, Instances and Elastic Metal servers still sold, per zone, in EUR; GPU Instances, priced per minute, at 60 times that per hour, exactly. Windows Instances, Apple silicon, Dedibox and monthly Elastic Metal prices are left out. GPU memory from the Instance API's `GET /instance/v1/zones/{zone}/products/servers` (unauthenticated) |
| `upcloud` | UpCloud | Scrape | The public [cost calculator](https://calc.upcloud.com/cloud-servers)'s page data, which embeds the price list of every zone (as the API's `GET /1.3/price` returns it, in euro cents per hour) and the plan list (`GET /1.3/plan`); the API itself needs an account. Prices in EUR; Cloud Server plans capped at 672 hours a month, GPU plans uncapped; spot GPU plans left out. GPU memory from the [GPU Server configurations](https://upcloud.com/docs/products/gpu-servers/configurations/) docs |
| `vultr` | Vultr | API | `GET /v2/plans`, `GET /v2/plans-metal` (unauthenticated) |

A source with `enabled: false` is not collected: like a failing source it keeps its last files while they still validate (see [Freshness](#freshness)), and `status.json` marks it `DISABLED`. The files of a source marked `redistribute: no`, or removed from `sources.yaml`, are deleted by the next run, and `validate:data` and `site:build` reject any provider or vendor file that no source in `sources.yaml` publishes.

No source needs credentials. The scraped sources read data their providers' own pricing pages load, which is undocumented: each collector checks the page against floors measured from today's data (sizes, regions, coverage, and cross-checks where the page repeats a figure) and fails with `format_changed`, keeping the previous files, rather than publish a partial dataset.

Every instance record carries `resources` (vCPUs, memory and, for GPU instances, the GPU): an offer whose specs cannot be found is left out. Azure's price API has no specs, so they come from Microsoft's VM size documentation on [Microsoft Learn](https://learn.microsoft.com/azure/virtual-machines/sizes/overview), with constrained-vCPU and promotional sizes derived from their base size and the Azure pricing calculator's public data for sizes the documentation lacks. About 4% of priced Azure sizes are in neither and are not published. The collector fails with `format_changed`, keeping the previous files, if either source yields implausibly few sizes or fewer than 90% of priced offers resolve. A size given a partition of a GPU has `gpu.fraction` instead of `gpu.count`. `gpu.model` names a GPU the same way for every provider: the model as its vendor numbers it (`H100`, `A10G`, `MI300X`, `RTX 4000 Ada`, `RTX PRO 6000`, `Quadro RTX 6000`), without vendor, product line (Tesla, Instinct, Radeon PRO), marketing words (Tensor Core, Server Edition), an architecture beside a model number (Blackwell), form factor (SXM, PCIe, NVL) or memory size, which is `gpu.vram_gb`. GPU families (NC, ND, NG, NV) are classed `RESOURCE_CLASS_GPU`. The documentation is the size articles the Virtual Machines table of contents (`toc.json`) lists under `sizes/`, plus the size articles those pages link to that it no longer lists (a retired series such as NCv3, still priced), each requested as Markdown (`Accept: text/markdown`), which Learn serves with includes expanded: about 215 requests to learn.microsoft.com. Learn has no commit to pin, so a documentation change during a run can mix two versions. A full Azure collection is about 85 price pages, fetched while the specs are read: 57 s measured (2026-12-17), about 5 minutes when the API throttles (HTTP 429) and the client backs off.

### Units

Every size is taken in the unit its source states, literally: MB is 10^6 bytes, MiB 2^20, GB 10^9, GiB 2^30, TB 10^12 and TiB 2^40, whatever a plan's name rounds the figure to (Linode's "Linode 4 GB" has memory 4096 MB, 3.814697265625 GiB). Where a figure carries no unit, the unit its source's documentation defines for that field is used. `memory_gib` is converted to GiB and `storage_gb` and `vram_gb` to GB with exact arithmetic (GiB × 1.073741824 GB, MiB × 0.001048576 GB, TiB × 1,099.511627776 GB, TB × 1,000 GB; GB × 0.931322574615478515625 GiB, MB × 0.000931322574615478515625 GiB), rounded once to a float64; a per-GPU share of a total that is not a terminating decimal is rounded to the byte. Each figure follows its own source's label, so one size can differ between providers that label it differently (AWS's "80 GiB" H100 is 85.89934592 GB, Azure's "80GB" H100 is 80; a GCP "8 GiB" machine type has 8 GiB, an Azure "Memory (GB)" 16 is 14.901161193847656 GiB).

| Source | `memory_gib` from | `storage_gb` from | `vram_gb` from |
|---|---|---|---|
| `aws` | Price List `Memory`, GiB ("8 GiB") | Price List storage, GB ("2 x 900 GB NVMe SSD"; the unit is often omitted, and the instance type documentation states the same volumes in GB) | Instance type documentation, GiB ("640 GiB (8 x 80 GiB)"), except the Rubin's GB ("2,016 GB (8 x 252 GB)"); AWS Batch guide, GiB and TiB; the G7 product page, GB |
| `azure` | Size documentation tables, the unit their header states: GiB ("Memory (GiB)", "Memory: GiB") on most series, GB ("Memory (GB)") on the Ev4–Ev7, Dnv6 and HB/HC/HX pages; pricing calculator `ram`, unitless, kept as GiB (see below) | none | Accelerator tables, GB ("Accelerator-Memory (GB)"); specs includes, GB ("(80GB)") except the GB200's GiB ("(192 GiB)"); pricing calculator, GB ("80GB") |
| `cherry` | Plans API `specs.memory`, the unit it states (`"total": 16, "unit": "GB"`) | Plans API `specs.storage`, count times size in the unit it states (GB, TB) | none |
| `digitalocean` | Catalog `memory_gb`, whose unit is `GIB`; pricing pages, GiB ("512 MiB", "2 GiB" rendered from GiB figures) | Catalog `disk_gb`, whose unit is `GIB`; pricing pages, GiB ("50 GiB") | Catalog `gpu_vram_gb`, unit `GIB`; GPU pricing page, GB ("GPU Memory 80 GB") |
| `fly` | Preset labels, MB or GB ("256MB" is 0.2384185791015625 GiB, "2GB" 1.862645149230957) | none | none |
| `gcp` | Pricing pages, the unit the cell states (nearly all "8 GiB"; the A2 Ultra and A3 components "Memory: 1,871GB"), else the column's: "Memory (GiB)" (M4N) GiB, a plain "Memory" with bare figures (C4N) GB, as Google's [machine type documentation](https://cloud.google.com/compute/docs/network-optimized-machines) heads the same figures "Memory (GB)" | Pricing pages' Local SSD, GiB ("375 GiB", "SSD: 3000 GiB") | GPU documentation, GB ("GPU memory (GB HBM3)"); pricing pages' GPU tables, GB ("24 GB GDDR6") |
| `hetzner` | Category pages' RAM, GB ("4 GB") | Category pages' drive, GB ("40 GB") | none |
| `latitude` | Plans `memory.total`, GB: unitless, and the API reference filters plans by "The ram size in Gigabytes" (the page renders "384 GB") | Plans `drives` (count times size), the unit each size states ("960GB", "3.8TB"), else GB ("The disk size in Gigabytes") | Plans `vramPerGpu`, GB ("VRAM per GPU in GB") |
| `linode` | Types API `memory`, MB: the types reference gives no unit, and the [Linode a type deploys](https://techdocs.akamai.com/linode-api/reference/get-linode-instance) states the same figure as "The amount of RAM, in MB" | Types API `disk`, MB ("The Linode type's disk size in MB") | [Akamai's GPU documentation](https://techdocs.akamai.com/cloud-computing/docs/gpu-compute-instances), GB ("20 GB GDDR6") |
| `oci` | Shapes documentation, GB ("Memory (GB)", "CPU Memory (GB)") | Shapes documentation, the unit the cell states ("2 x 960 GB NVMe", "27.2 TB NVMe SSD") | Price list GPU table, GB ("8x NVIDIA H100 80GB"); else the documentation's total "GPU Memory (GB)" over the GPU count |
| `ovh` | Catalog `memory.size`, "Size of the RAM in Gb" (API schema), read as GB as the pricing pages state the same figures ("8 GB"); `sizeUnit` where stated (metal, GiB) | Catalog disk `capacity` times `number`, "Disk capacity in Gb", read as GB ("400 GB NVMe") | Catalog `gpu.memory.size`, Gb read as GB ("1x L4 (24 GB GDDR6)") |
| `scaleway` | Catalog `ram.size`, bytes ("The size of the RAM in bytes") | Catalog `storage.total`, bytes ("The total size of the storage in bytes"; Elastic Metal local disks, none for Instances) | Instance API `gpu_info.gpu_memory`, bytes ("RAM of a single GPU, in bytes"); none for Elastic Metal |
| `upcloud` | Plan list `memoryAmount`, MiB (`1xCPU-2GB` has 2048, which the docs' plan tables state as "2 GiB"; the API states account memory limits "in MiB"), checked against the GiB in the plan name | none: a plan's bundled storage is block storage, published as `attrs.plan_storage_gib` | [GPU Server configurations](https://upcloud.com/docs/products/gpu-servers/configurations/), GB ("24 GB GDDR6") |
| `vultr` | Plans API `ram`, MB ("The amount of RAM in MB") | Plans API `disk` (times `disk_count`), GB ("The disk size in GB") | Plans API `gpu_vram_gb`, GB; the archived pricing page's "GPU RAM", GB |

The Azure pricing calculator's `ram` carries no unit and its own display strings disagree: its sizes table renders it in GiB ("{0} Gib" under "RAM", and its Spot filter asks for "Min. RAM (GiBs)") while its size drop-down says "GB RAM". It is kept in GiB, as the table states it; it applies only to sizes the documentation lacks.

Hardware `specs` keep each figure as its source states it, with the unit in the key (no conversion). `intel-ark` has `base_frequency_ghz` and `max_turbo_frequency_ghz` ("2.00 GHz" is "2.00"), `cache_mb` ("35 MB Intel® Smart Cache" is "35"), `tdp_w` and `processor_base_power_w`; `cores` and `threads` are counts. A figure stated without a unit (a few Xeon D caches, "10240") is left out.

`amd-epyc` has `cores`, `threads`, `base_clock_ghz` and `boost_clock_ghz` (GHz), `l3_cache_mb` (MB, as AMD labels it), `tdp_w` (AMD's "Default TDP" in W, `155 / 170` where it gives two), `socket` and `series`; the 9006 series, for which AMD states a "Default CPU Power" instead of a TDP, has that string as `default_cpu_power` (`600W (CPU Power Range: 400W-600W)`).

`samsung` has `capacity_tb` or `capacity_gb`, the SKU's Storage attribute in the unit it states ("1 TB" is `capacity_tb` 1, "500GB" `capacity_gb` 500), and `interface` (`NVMe` or `SATA`) and `form_factor` (`M.2` or `2.5 inch`) as the product title states them; the page states no other specification. `model` is Samsung's product name and that capacity as stated (`990 PRO w/ Heatsink 1 TB`, `870 EVO 500GB`), so two SKUs can share a model (the 990 PRO w/ Heatsink's `MZ-V9P1T0CW` and `MZ-V9P1T0GW`); the id is the model code's (`samsung:ssd:mz-v9p1t0cw`).

`sandisk` has `capacity` as the store states it (`1 TB`, `1.92 TB`, `500 GB`; decimal units, as SanDisk defines 1 TB as 10^12 bytes), `endurance_tbw` (its "Endurance (TBW)" in terabytes written, `1,300` is `1300`), and `form_factor`, `interface`, `protocol`, `nand` and `thermal` (heatsink) as stated, several values joined with `, `.

## Licences

- Code: [AGPL-3.0-or-later](LICENSE).
- Data: [Open Database License (ODbL) 1.0](licenses/ODbL-1.0.txt), also published at the site root and the root of the `data` branch.
- Attribution: **"DC3 Network Inc."**
- Azure instance specs are derived from [Microsoft's Azure virtual machine size documentation](https://learn.microsoft.com/azure/virtual-machines/sizes/overview) on Microsoft Learn, © Microsoft.
- AWS GPU details are derived from the [Amazon EC2 instance types guide](https://docs.aws.amazon.com/ec2/latest/instancetypes/), the [AWS Batch user guide](https://docs.aws.amazon.com/batch/latest/userguide/gpu-jobs.html) and the [AWS Deep Learning AMI developer guide](https://docs.aws.amazon.com/dlami/latest/devguide/gpu.html), © Amazon Web Services, licensed under [CC BY-SA 4.0](https://creativecommons.org/licenses/by-sa/4.0/).
- GCP GPU memory is derived from [Google Cloud's GPU machine types documentation](https://cloud.google.com/compute/docs/gpus), © Google, licensed under [CC BY 4.0](https://creativecommons.org/licenses/by/4.0/).

## Adding a collector

1. Add the source to [`sources/sources.yaml`](sources/sources.yaml).
2. Create `pkg/collector/<source>/`: implement `collector.Collector`, call `collector.Register` in `init`, and import the package from [`pkg/collector/all`](pkg/collector/all/all.go). Keep provider response structs private to the package; emit only `dc3.pricing.v1` messages, with amounts as decimal strings and ids that never depend on response order or fetch time. A record in region `global` is rejected: for a provider that publishes global prices, fetch its region (or availability) list and pass both to `collector.ExpandGlobal`.
3. Make every request through the shared `collector.HTTPClient`. Never put a URL, header or upstream body into an error. Every daily collector runs at once (up to twenty-four), each for at most 20 minutes, and share the client's per-host rate limits, so keep per-run state inside `Collect`.
4. Record fixtures with `go tool mage fixtures:record <source>` (each file must stay under 1 MB) and add a fixture test in the package that builds its client with `collector.NewReplayClient`. Tests never touch the network. Recording and replay stop after `collector.FixturePages` pages of each listing, so a paginating collector must end its loop when `client.PageCapReached(page)` is true.
5. Run `go tool mage all`.

If the collector needs a secret, list it under `required_env`; without it the source is skipped (`SKIPPED_NO_CREDENTIALS`) and the run still succeeds. Maintainers add the secret to the `collect` environment.

To change the data contract, edit `proto/`, run `go tool mage proto:generate` and commit the regenerated `pkg/model` and `schema/`. Never edit either by hand.

## Contributing

Contributions need a signed Contributor License Agreement before a pull request can merge. See [CONTRIBUTING.md](CONTRIBUTING.md) and [CLA.md](CLA.md).
