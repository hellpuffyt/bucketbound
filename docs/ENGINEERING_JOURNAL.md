# Engineering journal

Decisions and evidence for version 0.1.0, 24 December 2026.

## 1. Is there room for this tool?

Searched on that day: GitHub repositories and code, and the web. READMEs were read; the other tools were
not run.

- [bucketgap](https://github.com/GillMacedo/bucketgap) is the closest. It checks that `le` and `quantile`
  values exist. Its README says that it does not check thresholds.
- [slo-kit](https://github.com/IanFoxDev/slo-kit) reports a threshold without a bucket, for its own SLO
  file and PHP library.
- [pint](https://github.com/cloudflare/pint) has no check that compares a percentile threshold with buckets.
- [histogram-quantile-audit](https://github.com/Shoukhin777/histogram-quantile-audit),
  [histogram-quantile-bound](https://github.com/recordbay-tools/histogram-quantile-bound) and
  [pooledbounds](https://github.com/zq9hlt0/pooledbounds) compute bounds from counts in their own input format.
- [prometheus-histogram-bench](https://github.com/kevinmingtarja/prometheus-histogram-bench) has only a
  README with one sentence.

## 2. Does the problem exist in rules that people use?

The riskiest assumption, so it was tested before the program was written.

- The rule file of Awesome Prometheus Alerts has 37 expressions with `histogram_quantile`. 35 compare it
  directly with a number, and the other 2 with a product such as `24*60*60`. So rules can be judged
  without running them.
- Its two Argo CD percentile alerts ask for more than 30 and 60 seconds. The highest buckets in the Argo CD
  source are 20 and 16, also in release 3.6.7. The collection calls these thresholds rough defaults.
- All five percentile alerts of the etcd project use thresholds that are not bucket bounds. Its buckets
  double each time (0.256, 0.512, 1.024) and the thresholds are round numbers.

## 3. What was left out, and why

- **Buckets with the smallest error.** The first plan was an optimiser. It needs raw values, and a
  metrics page has none. A bound at each threshold needs no data and settles the alert completely.
- **The current range of each percentile.** A metrics page has totals since the start of the service, not
  the time window of the alert. Others already compute ranges.
- **JSON output and dashboards.** Nobody has asked yet.

## 4. Faults found while building

- A bound at infinity was "equal" to every number, because the allowed difference was infinite too. All
  suggestions disappeared. Found by running the etcd example.
- With `<`, the random test against Prometheus found that "decided" is not true for a percentile exactly equal to
  the threshold. Buckets cannot show this case. It is in [limits.md](limits.md).
- The first run of `tools/faults.sh` missed two faults: a comparison with the number on the left, and a
  second bucket list. Both now have tests.
- A second look found that NEVER FIRES was claimed when only one of several bucket lists was too short.
  A test with the Prometheus engine shows that the sum of 10 and 20 as highest bounds can fire above 15.
- A Gitaly alert was judged with the gRPC buckets of etcd without a word, because the `job` label was not
  in the file. Ignored labels are now named.
- An aggregation without `le` was called decided, although Prometheus then returns nothing.

## 5. Independent review of commit ad49bc4

Somebody who did not build the tool tried to break it. Every reproduction became a test that failed
first, in `review_test.go`.

- Joined pages of two services were merged into one invented bucket list and called decided. Pages are
  now separate files, and a joined page is refused.
- Known-bad calculations were on a list, and everything else was trusted. So a native histogram, a
  `count`, a division by the total and an average got wrong verdicts. Now only rates, sums and constant
  factors are followed, and everything else is NOT CHECKED.
- The rounding for bucket helpers was also used for the highest bound, where Prometheus is exact.
- Control characters in an alert name could clear the terminal and fake a result line.
- Alerts were skipped without a word if their recording rule was in another file or had other labels, for
  `histogram_quantiles`, and in a Kubernetes List.
- NEVER FIRES was said about alerts with other parts that can still fire. It is now NEVER TRUE.
- Every guess failed CI, so teams would have switched the check off. `--allow-guess` was added.
- All 37 public expressions were run again with a made-up bucket list for each metric, and all were
  followed. This showed that vLLM has colons in the names of ordinary metrics, which are not reported
  if a metrics page has them.
- Bucket lists were built again for every alert. With 600,000 series and 100 alerts a run now takes about
  3 seconds.

A second review of commit 394ec1b found that `--allow-guess` forgave an alert that can never fire for one
of two services, or whose second bucket list was not checked; that the bounds 0.15 and
0.15000000000000002 of two services counted as one; and two more comparisons skipped without a word. All
have tests that failed first.

## 6. Test results

macOS 27 on Apple silicon, Go 1.27.3:

```text
$ go test -cover ./...
ok  	github.com/hellpuffyt/bucketbound	1.431s	coverage: 95.0% of statements
$ ./tools/faults.sh
49 of 49 faults caught
```

The 6,000 random cases were 2,417 decided, 1,729 guesses, 929 that always fire and 925 that never fire.
The random numbers have fixed seeds, so every run is the same.

The same tests, compiled for Linux arm64, pass in an Alpine container. `tools/faults.sh` ran on macOS only.
