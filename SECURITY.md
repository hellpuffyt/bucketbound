# Security

## Reporting a problem

Use GitHub's private vulnerability reporting: the **Security** tab of this repository, then **Report a
vulnerability**. Please do not open a public issue for it. Only the latest version gets fixes.

## What to know

- bucketbound reads the files you name and prints text. It writes no files and sends nothing over the
  network.
- Control characters in names are printed as escapes, so a rule file cannot change your terminal or fake
  a result line.
- There is no limit on the size or nesting of the files. Set a time limit in CI if strangers can send you
  rules.
- Metrics and rules can contain host names and customer names. Look before you share the output.
