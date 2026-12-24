# Exact limits

**Equal to the threshold.** A value of exactly 0.5 is counted in the bucket that ends at 0.5, together
with 0.4999. So with `>=` and `<`, buckets cannot tell a percentile of exactly the threshold from one a
little below it. bucketbound still calls these alerts decided. `>` and `<=` do not have this case.

**The highest bucket.** Prometheus reports the highest finite bound for everything above it. So with a
highest bucket of 10, `> 10` never fires but `>= 10` is decided. For `> 10` you need a bound above
10. bucketbound suggests twice the threshold; any higher bound works.

**Old metrics files.** The result is about the bounds in the file. A service that was updated since can
have others.

**Labels.** A label in the rule that is not on the series in the file, such as `job`, is taken to be
added by Prometheus and is ignored. If you join pages of services that share a metric name but have
different buckets, use `/federate`, which has those labels.

**Different bucket lists.** If the series that a rule matches have different lists, every list is
judged and the worst is shown. A threshold that is a bound in all of them is still decided after
`sum by (le)`. While you roll out new buckets, old and new lists exist side by side, and an alert can be
a guess until all instances have the new one.

**NOT CHECKED on purpose.** Thresholds that are not fixed numbers, `==` and `!=`, averages of
percentiles and other calculations with them, and metric names given as a pattern.

**Not looked at.** `histogram_fraction`, comparisons that only happen in Alertmanager or Grafana, and
rules inside Helm templates. Render those first with `helm template`.

**Rounding.** A threshold within one part in a billion of a bound counts as equal, because bucket helpers
produce bounds such as 0.15000000000000002.

**Prometheus version.** The tests use the engine of Prometheus 3.17 (module v0.317.0).
