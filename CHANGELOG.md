# Changelog

## 0.1.0 (24 December 2026)

First version.

- Says which percentile alerts in Prometheus rule files are a guess, never fire or always fire with the
  buckets of a saved `/metrics` or `/federate` page.
- Follows recording rules and constant factors. Reads Kubernetes PrometheusRule manifests.
- Suggests buckets that decide the alerts.
- Exit codes 0, 1 and 2 for CI. `--allow-guess` fails only for alerts that can never or always fire.
