# How the pictures were made

`tools/screenshots.py` runs the commands below in `examples/` and draws what they print. Nothing is
edited.

```sh
go build .
pip install pillow==12.0.0
python tools/screenshots.py
```

It needs macOS, because it uses the system font Menlo.

| Picture | Command |
|---|---|
| `argocd-*.png` | `bucketbound argocd-metrics.txt argocd-rules.yml` |
| `etcd-*.png` | `bucketbound etcd-metrics.txt etcd-rules.yml` |
| `social-preview.png` | the command and the first 7 lines of the Argo CD output |

`etcd-metrics.txt` was saved from one member of a three-member etcd 3.7.5 cluster on one machine, started
with `--metrics extensive`, after 40 `etcdctl put` commands. It was then cut down to the four histograms
that the alerts read, and to three gRPC methods. `argocd-metrics.txt` is not a scrape: it has the bucket
lists from the Argo CD source, with every count at 0.
