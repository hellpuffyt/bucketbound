# bucketbound

Your alert says `p99 > 0.5`, but Prometheus only knows how many requests fell into each histogram
bucket, so the alert can be a guess, or never fire at all.

<picture>
  <source media="(prefers-color-scheme: dark)" srcset="docs/images/argocd-dark.png">
  <img src="docs/images/argocd-light.png" width="822" alt="bucketbound argocd-metrics.txt argocd-rules.yml prints: ArgoCD repo server slow git operations, p95 of argocd_git_request_duration_seconds > 30, NEVER FIRES, the highest bucket is 20 and Prometheus never reports a percentile above it. ArgoCD application controller slow reconciliation, p95 of argocd_app_reconcile > 60, NEVER FIRES, the highest bucket is 16. Then it lists buckets that would decide both alerts.">
</picture>

These are two alerts from a [popular public collection](https://github.com/samber/awesome-prometheus-alerts/blob/303898342160b5e203897bdeebb50e33ae682da0/_data/rules.yml),
checked on 24 December 2026 against bucket lists copied from the Argo CD source. The collection calls
both thresholds "a rough default" to adjust. But even if every reconciliation took an hour, Prometheus
would report 16 seconds, so the second alert stays silent.

bucketbound reads your rule files and a saved `/metrics` page, and says which percentile alerts your
buckets cannot decide. Then it suggests buckets that can. It works offline and changes nothing.

## Install

You need Go 1.26.10 or later on Linux or macOS. (Go 1.21 and later download it by themselves.)

```sh
git clone https://github.com/hellpuffyt/bucketbound.git
cd bucketbound
go build .
```

## 60-second example

etcd publishes [five percentile alerts](https://github.com/etcd-io/etcd/blob/v3.7.5/contrib/mixin/alerts/alerts.libsonnet).
`examples/etcd-metrics.txt` is from a real etcd 3.7.5 cluster:

```sh
./bucketbound examples/etcd-metrics.txt examples/etcd-rules.yml
```

<picture>
  <source media="(prefers-color-scheme: dark)" srcset="docs/images/etcd-dark.png">
  <img src="docs/images/etcd-light.png" width="754" alt="bucketbound etcd-metrics.txt etcd-rules.yml marks all five alerts as GUESS. For example, p99 of etcd_disk_wal_fsync_duration_seconds > 0.5: 0.5 is inside the bucket from 0.256 to 0.512, so a real percentile anywhere in that bucket can be reported on either side of 0.5. It then suggests moving one bucket bound for each threshold.">
</picture>

With your own service:

```sh
curl -s http://localhost:8080/metrics > metrics.txt
./bucketbound metrics.txt rules/*.yml
```

For several services, give each page as its own file. Do not join them: two services can have the same
metric with different buckets. Files that end in `.yml`, `.yaml`, `.json` or `.rules` are read as rules,
all others as metrics:

```sh
./bucketbound api.txt worker.txt rules/*.yml
```

You can also take all buckets from a Prometheus server:

```sh
curl -sG http://localhost:9090/federate --data-urlencode 'match[]={__name__=~".+_bucket"}' > metrics.txt
```

| Result | Meaning |
|---|---|
| `GUESS` | The threshold is inside a bucket. While the percentile is in that bucket, the alert can be wrong. |
| `NEVER FIRES` | The threshold is outside what Prometheus can report with these buckets. |
| `ALWAYS FIRES` | The same, for the other direction, such as `p99 < 30` with a highest bucket of 10. |
| `NEVER TRUE`, `ALWAYS TRUE` | The same for one comparison inside a longer rule, which can still fire because of its other parts. |
| `NOT CHECKED` | bucketbound could not follow this alert, or its metric is not in the file. The reason is printed. |

| Exit code | Meaning |
|---|---|
| 0 | The buckets decide every percentile alert that was found, or none was found. |
| 1 | At least one alert is a guess, or can never or always fire. |
| 2 | Something could not be read or checked. |

Pass every rule file. An alert on a recorded percentile is skipped without a message, and can so exit
with 0, if its recording rule is not given and its name has no colon.

In CI, start with `--allow-guess`. It prints guesses, but fails only for alerts that can never or always
fire and for those that could not be checked, even if that is so for only one of several bucket lists:

```sh
./bucketbound --allow-guess metrics.txt rules/*.yml
```

You can fix an alert in two ways: use the suggested buckets, or change the threshold to a bound that
you already have. The second needs no change to the service.

## How it works

`histogram_quantile` finds the bucket that holds the percentile, then draws a straight line through
that bucket as if the values were spread evenly. So Prometheus always knows on which side of a bucket
bound the percentile is, and never where it is inside a bucket. Two cases with etcd's buckets, both
checked in the tests with the query engine of Prometheus:

| 1000 values | Real p99 | Prometheus says | Alert |
|---|---|---|---|
| 988 requests of 0.05 s, 12 of 0.24 s | 0.24 | 0.125 | `> 0.15` stays silent |
| every fsync takes 0.26 s | 0.26 | 0.509 | `> 0.5` fires |

bucketbound parses the rules with the parser of Prometheus. It follows recording rules, `rate` and
similar functions, `sum`, constant factors such as `* 1000`, and functions that pass a percentile on,
such as `max` and `max_over_time`. Anything else is NOT CHECKED. It only needs the bucket bounds, so an idle service is fine.

A suggestion moves the nearest bound to the threshold, which keeps the number of series the same. It
adds a bound instead if another alert or an `le="..."` selector in the rules needs the old one, or if
the nearest is the highest.

## What it does NOT do

- It does not say how likely a wrong alert is, only that the buckets allow it. In the etcd example, 0.5
  against a bound of 0.512 can hardly miss a slow disk, but it can fire at 0.26.
- It does not see dashboards. Check them for `le="..."` before you move a bound.
- It does not find the buckets with the smallest error for every percentile. That needs raw values,
  which a metrics page does not have.
- It does not read native histograms, where this error is much smaller.
- It does not check rules beyond parsing the expressions. Use `promtool check rules` for that.

[docs/limits.md](docs/limits.md) has the exact edge cases.

## Neighbours

| Tool | Use it when |
|---|---|
| [Native histograms](https://prometheus.io/docs/specs/native_histograms/) | You can switch. Their buckets are narrow, so the error is small. |
| [MetricsQL](https://docs.victoriametrics.com/victoriametrics/metricsql/#histogram_quantile) | You use VictoriaMetrics: `histogram_quantile` can return the lower and upper bound of the estimate. |
| [bucketgap](https://github.com/GillMacedo/bucketgap) | You want to find `le` and `quantile` selectors that match nothing, also in Grafana. It does not check thresholds. |
| [slo-kit](https://github.com/IanFoxDev/slo-kit) | You write PHP: it puts a bucket at every threshold of its own SLO file and checks that. |
| [pint](https://github.com/cloudflare/pint) | You want a general linter for Prometheus rules. |
| [histogram-quantile-audit](https://github.com/Shoukhin777/histogram-quantile-audit), [pooledbounds](https://github.com/zq9hlt0/pooledbounds) | You have bucket counts and want the range a percentile must be in. |

## Tests

```sh
go test ./...
./tools/faults.sh
```

The tests compare 6,000 random verdicts with the real query engine of Prometheus. The second command
puts 49 deliberate faults into a copy of the code, one at a time, and checks that the tests catch each
one. It needs Perl.

## Licence

[MIT](LICENSE). The licences of the dependencies are in [docs/dependencies.md](docs/dependencies.md).
