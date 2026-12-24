# Exact limits

**Equal to the threshold.** A value of exactly 0.5 is counted in the bucket that ends at 0.5, together
with 0.4999. So with `>=` and `<`, buckets cannot tell a percentile of exactly the threshold from one a
little below it. The other way round, if the percentile is the very last value in that bucket,
Prometheus reports 0.5 even if the value was 0.4. bucketbound still calls these alerts decided. `>` and
`<=` do not have these cases.

**The highest bucket.** Prometheus reports the highest finite bound for everything above it. So with a
highest bucket of 10, `> 10` never fires but `>= 10` is decided. For `> 10` you need a bound above
10. bucketbound suggests twice the threshold; any higher bound works. This bound is compared to the last
digit: with a highest bucket of 0.7999999999999999, `>= 0.8` never fires.

**Zero.** Prometheus reports a little more than 0 even if every value is exactly 0. bucketbound calls
`> 0` decided all the same, because it is mostly used to ask whether there is any data.

**Old metrics files.** The result is about the bounds in the file. A service that was updated since can
have others.

**Labels.** A label in the rule that is not on the series in the file, such as `job`, is taken to be
added by Prometheus and is ignored; the last line of the output names these labels. That includes a
mistyped label. The same is true for labels that a rule selects on a recorded metric. So a rule for one
service can be judged with the buckets of another, if both use the same metric name, such as
`grpc_server_handling_seconds`. Use a `/federate` page if that can happen: it has the labels.

**Different bucket lists.** If the series that a rule matches have different lists, every list is
judged and the worst is shown. If only some of them can never fire, the result is GUESS. A threshold
that is the same bound in all of them is still decided after `sum by (le)`. While you roll out new buckets, old
and new lists exist side by side, and an alert can be a guess until all instances have the new one.

**Joined pages.** A file with the same series twice is refused, because it is probably two pages in one.
If the pages of two services were joined and have no series in common, the file is fine.

**Recording rules.** Pass every rule file that your alerts need. By convention, only recorded metrics
have a colon in the name. So a comparison with such a metric is NOT CHECKED if no given rule records it,
because it could be a percentile. It is not reported if a `/metrics` page has the metric, as with vLLM.
A recorded percentile without a colon in its name cannot be told from any other metric, and is not
mentioned.

**Other YAML documents.** PrometheusRule manifests are read, also inside a `kind: List` from kubectl.
Rules in the text of a ConfigMap, or in a List inside a List, are not. The output says how many documents had no rules.

**NOT CHECKED on purpose.** Thresholds that are not fixed numbers, `==` and `!=`, averages of
percentiles and other calculations with them, metric names given as a pattern, `histogram_quantiles`,
native histograms, and buckets that go through anything but rates, sums and constant factors. An average
of buckets, for example, is wrong when the series have different bucket lists.

**Not looked at.** `histogram_fraction`, comparisons that only happen in Alertmanager or Grafana, and
rules inside Helm templates. Render those first with `helm template`.

**Rounding.** A threshold within one part in a billion of a bound counts as equal, except at the highest,
because bucket helpers produce bounds such as 0.15000000000000002. With a factor in the rule, such as
`* 100 >= 230` at a highest bucket of 2.3, rounding in Prometheus can still make a decided alert stay silent.

**Prometheus version.** The tests use the engine of Prometheus 3.17 (module v0.317.0).
