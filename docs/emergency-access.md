# Getting back into a router after a network change

Every network change the panel applies waits for you to confirm that the panel
still answers. If you do not confirm, the router puts the previous settings
back by itself. So in most cases the way back is simply: **do nothing and wait**
— the panel tells you the time, usually under two minutes.

Use this guide if a confirmed change cut off access or an interrupted
change left the panel unable to save edits. The commands work without
the panel or its configuration. In failsafe mode, run `mount_root` first.

## What the command does

```sh
veilbridged -restore-network
```

- Puts back the **network, firewall and address-handout settings** from before
  the last change that stuck. Changes the router undid by itself are skipped —
  their settings are the same as now.
- Touches nothing else: Wi-Fi, the system settings and passwords stay as they
  are.
- Before it writes anything, it keeps the current settings as a restore point,
  and prints the command that undoes the restore.
- If a change is still waiting for confirmation, it does nothing and tells you
  when the router will undo that change by itself (exit code 2). Add `-force`
  to restore anyway.

To see what can be restored, and to go further back than the last change:

```sh
veilbridged -list-restore-points
veilbridged -restore-point uci-20260926T163000Z
```

The router keeps the last five restore points; the panel takes one before every
change it applies.

## If the panel blocks changes

Run this read-only check on the router console or over a cable via ssh.
It lists network differences and gives the commands for the current problem.

```sh
veilbridged -list-restore-points
```

- **Still waiting for confirmation**. Wait for automatic rollback. During a
  normal confirmation window the command to keep settings refuses to run.
- **Usable snapshot, unfinished recovery**. First run
  `/etc/init.d/veilbridge restart` to retry rollback. Check the list again.
  If recovery failed on restart, fix the cause and retry or use the manual
  choice below. A failed restart can be detected even before the old
  confirmation deadline.
- **Missing or damaged snapshot, or malformed journal**. Automatic rollback
  cannot use that evidence. Check the current settings, including Wi-Fi.
  If the journal itself cannot be read, fix storage or permissions first.
- **No unfinished change**. If the panel still blocks writes, restart the
  service. A completed change needs no manual acceptance.

Both network restore commands return 2 if an unfinished change remains
and no network files can be restored. This can happen when only Wi-Fi
changed. With no pending problem, identical settings give exit code 0.
A forced network restore can still replace different network files and
end a pending change. It discards staged edits. Its `-force` flag alone
never accepts an unresolved change when there is nothing to restore.

### Keep checked settings after rollback fails

Only do this if you have checked the files and accept the current state.
**A change may have applied only partially**, and running services may
still use different settings. This choice ends automatic rollback.

```sh
veilbridged -keep-current -force
```

This separate command leaves configuration files and any staged draft
untouched. It saves a snapshot of the current files within the usual
five-point history and archives the exact journal bytes in
`/etc/veilbridge/pending-apply.json.archive` (mode `0600`, replaces the
previous archive). Keep both private. It records completion only after
verifying both. It never reloads services or starts the panel.

After success run `/etc/init.d/veilbridge restart`, then review any draft
in the panel before applying further edits. In failsafe mode, reboot
after success instead. On a storage error (exit 1), free space if needed,
check permissions and retry the same command **before restarting**.
After an interruption, check the list again. Repeating the command after
completion leaves the files alone. Do not remove the journal manually.

## Way 1: ssh over a cable

1. Plug a computer into one of the router's **local** (LAN) ports.
2. Open the panel at the router's local address (by default
   `http://192.168.1.1:8080`). If it answers, you can fix the setting there.
3. If it does not: `ssh root@192.168.1.1` (use the router's local address if
   you changed it) and run `veilbridged -restore-network`.

## Way 2: a console

A router with a serial console, or a virtual machine with a console on its
hypervisor, gives you a shell with no network at all. Log in and run
`veilbridged -restore-network`.

## Way 3: OpenWrt failsafe mode

When there is no network way in at all — the local address itself is broken —
OpenWrt's failsafe mode starts the router with default network settings and a
root shell, ignoring the saved configuration.

1. Enter failsafe mode. On most routers: power it on and, when the status light
   starts blinking fast, press any button (often reset or WPS) once. The exact
   way depends on the model — see the
   [OpenWrt failsafe guide](https://openwrt.org/docs/guide-user/troubleshooting/failsafe_and_factory_reset).
   On a console, press `f` and Enter when asked during boot.
2. Give your computer the address `192.168.1.2`, mask `255.255.255.0`, and
   plug it into a LAN port. Then `ssh root@192.168.1.1` (no password in
   failsafe mode).
3. Make the saved configuration and VeilBridge available, restore, reboot:

   ```sh
   mount_root
   veilbridged -restore-network
   reboot -f
   ```

If the command says the services could not reload, that is expected in failsafe
mode — the files are already back, and the reboot applies them.

## Last resort

A factory reset (`firstboot` in failsafe mode, or holding the reset button for
longer than five seconds on most routers) erases **all** settings, VeilBridge's
included. Use it only if none of the above works.

## Verified on

- A Cudy WR3000S v1 (OpenWrt 25.12.5): a firewall rule blocking the panel from
  the internet side, confirmed from inside and still in place after the
  confirmation window; `veilbridged -restore-network` over ssh put the firewall
  back byte for byte and the panel answered again.
- An x86-64 OpenWrt 23.05.5 virtual machine: an uplink change that cut the
  machine off completely (panel and ssh), confirmed from inside — restored from
  the hypervisor console; and again the same way from **failsafe mode**
  (`mount_root`, restore, reboot), after which the machine came up with its
  settings back.
- The same router, with a change still waiting for confirmation: the command
  refused and named the time the router would undo it — which it then did.

## Routing protection during startup

OpenWrt loads the applied subnet rules after the boot modules and before
sysctl enables forwarding. VeilBridge owns the hooks in `inet veilbridge`.
The forward hook keeps checking the selected tunnel interface and mark
after the panel starts. Direct exceptions take precedence. Traffic addressed
to the router, replies to inbound connections and the tunnel's own transport
remain outside this restriction.

**Disabling panel autostart leaves routing protection in place.** The
separate `/etc/rc.d/S10veilbridge-boot` step still runs on boot. Protected
destinations may be unreachable while the tunnel is down.

**Releasing protection or removing VeilBridge can send traffic directly
to the internet.** Isolate sensitive clients first. To allow direct access
deliberately, run `veilbridged -release-routing -force` from the console
or remove the package with `apk del veilbridge` or `opkg remove veilbridge`.

The panel keeps saved edits in its configuration. The applied rules live in
`/etc/veilbridge/routing.json`, with a checksum. The separate
`routing.json.clients` marker remembers the protected interfaces. An empty
marker list also records a completed migration. Keep the whole directory
together when backing it up. During the first upgrade, the old in-memory
snapshot wins over saved edits, even when empty. Without a previous
snapshot the first migration uses the saved rules once.

If the applied file is missing or damaged with protection active, the router
blocks outbound forwarding from the remembered interfaces, including direct
exceptions. The panel and SSH are still reachable locally once their services
start. Review the saved list on the Rules page and apply it. Applying an
empty list allows direct internet access.

**Flow offloading can send established traffic outside the tunnel.** An
existing policy is restored even with offloading on. VeilBridge refuses to
apply additional tunnel destinations, including the whole internet, while
either offload mode is enabled. In OpenWrt, open Network → Firewall →
General Settings, disable software and hardware flow offloading, save and
apply, then apply the rules in VeilBridge. Reconnect existing clients and
verify the path. VeilBridge does not change those settings.

### Release protection from the console

**This permits direct internet access, including traffic previously sent
through the tunnel.** Isolate sensitive clients first. If the panel is down,
use a local console or SSH. Do not apply rules concurrently. Run the
following only if direct access is acceptable.

```sh
veilbridged -release-routing -force
```

This saves an empty applied policy and replaces the live VeilBridge rules.
It keeps profiles and saved edits. Restarting the service or router does
not reapply those edits. To restore protection, review and apply the rules
in the panel. If the command reports an error, check the router before
assuming that forwarding is open or protected.

### Return to v0.2.1

Have a verified local package for the router's CPU, a backup of
`/etc/veilbridge`, working console access and no pending changes. The
older release lacks startup protection. **Traffic may leave directly as soon
as you release protection.** Keep sensitive clients disconnected.

On **apk**, removing VeilBridge can also remove automatically installed
dependencies. Without internet access, the older package alone cannot
bring them back. Keep the console open and stop at any failed check.

1. **Before releasing protection**, save the verified v0.2.1 package as
   `/tmp/old.apk`. Make the installed dependencies explicit and simulate
   both operations offline. Only use `--allow-untrusted` with the package
   you verified. Check that the removal plan keeps the dependencies and
   removes only VeilBridge. If anything is missing, stay protected until
   you have the matching packages for this OpenWrt build and kernel.

   ```sh
   apk --no-network add kmod-tun nftables
   apk --no-network --simulate add --allow-untrusted /tmp/old.apk
   apk --no-network --simulate del veilbridge
   ```

2. Release protection with the console command above. **Direct traffic is
   now possible.** Keep `/etc/veilbridge` intact. Remove the current package
   and check that the dependency and configuration remain.

   ```sh
   apk --no-network del veilbridge
   apk --no-network info -e kmod-tun
   test -s /etc/veilbridge/config.json
   test ! -e /etc/rc.d/S10veilbridge-boot
   nft list table inet veilbridge
   ```

   The last command should report that the table does not exist. Stop if
   the table is still present or the check failed for another reason.

3. Install the local copy. Check for v0.2.1 and a running service.

   ```sh
   apk --no-network add --allow-untrusted /tmp/old.apk
   veilbridged -version
   /etc/init.d/veilbridge running
   ```

4. Sign in locally and check your profiles. Reboot with clients still
   isolated. Repeat the version, service and `kmod-tun` checks, verify
   `test -c /dev/net/tun`, sign in again and check local SSH and ordinary
   internet access. Check the tunnel separately before relying on it.

On **opkg**, first verify that the dependencies are installed and that
you have matching local copies. Release protection, run
`opkg remove veilbridge` without automatic dependency removal, keep
`/etc/veilbridge` and check for the same absent boot script and table.
Use `opkg install /tmp/old.ipk` with the verified file, then repeat the
version, service and access checks above. Use `opkg status kmod-tun`
to confirm the module is installed.

If you later upgrade from v0.2.1 to a version with startup protection,
keep clients isolated until you verify the rules and traffic path. Apply
the reviewed rules explicitly if needed. v0.2.1 did not route forwarded
traffic through the tunnel or write a temporary routing snapshot.

A direct downgrade through apk runs the incoming package's upgrade
scripts. The previous live table can remain even when apk reports success.
If you already replaced the package directly, **reboot the router** with
sensitive clients still isolated. Verify the absence of the early script and
table and check ordinary internet access before reconnecting clients.
