# cmd/veilbridged

Entry point for the VeilBridge agent daemon. Wires together the Router Core API,
the embedded web UI (built with `-tags ui`), and the platform adapter selected at
runtime (OpenWrt only; anything else is refused).

Flags:
- `-config <path>` — config file (default `/etc/veilbridge/config.json`).
- `-set-password <pw>` — set the admin password and exit (first-run setup).
- `-listen <addr>` — HTTP listen address (overrides config; default `:8080`).
- `-dev` — enable the OpenAPI spec + Swagger UI endpoints (off in production, D-9).
- `-dump-openapi` — print the code-generated OpenAPI YAML and exit (CI snapshot, D-8).
- `-demo` — serve sample data from an in-memory adapter: no OS access, no
  tunnels. The way to run the panel off a router (UI work, screenshots).
- `-version` — print the build version and exit.
- `-restore-network` — put back the network, firewall and address-handout
  settings from before the last change that stuck, and exit (emergency access,
  see [docs/emergency-access.md](../../docs/emergency-access.md)).
- `-restore-point <id>` — like `-restore-network`, from the given restore point.
- `-list-restore-points` lists network differences and gives recovery commands
  for an unfinished change.
- With `-restore-network` or `-restore-point`, `-force` overrides the confirmation
  wait for a network restore. If there is nothing to restore and the journal
  still blocks changes, both commands exit with code 2.
- `-keep-current -force` accepts a possibly partial change after you have
  checked the settings and rollback cannot finish. It leaves any draft alone.
  Restart the service explicitly before editing again. See
  [emergency access](../../docs/emergency-access.md).

Graceful shutdown on SIGINT/SIGTERM.
