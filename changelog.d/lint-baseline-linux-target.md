The lint baseline is now checked for linux/amd64 on every computer, so files
built only for Linux count the same everywhere. CI installs the linter from its
v2.11.4 release binary instead of building it.
