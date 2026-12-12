#!/bin/sh
# Runs after the files are removed (opkg postrm).
#
# The config is deliberately NOT deleted: it holds the imported VPN nodes and
# their private keys, and `opkg upgrade` goes through remove+install. Silently
# wiping a user's tunnels during an upgrade would be unforgivable; leaving one
# directory behind after a deliberate uninstall is merely untidy, and the
# message below tells the user how to finish the job.
set -e

# opkg passes "upgrade <version>" during an upgrade (verified on OpenWrt 23.05).
# Saying "kept your settings" while upgrading would read like a warning about
# something that never happened, so stay quiet unless this is a real removal.
[ "${1:-remove}" = "upgrade" ] && exit 0

# opkg removes the license files and leaves the directory made for them
# (measured on OpenWrt 23.05). Take ours away; the shared parent goes only
# when nothing else is in it.
rmdir /usr/share/doc/veilbridge 2>/dev/null || true
rmdir /usr/share/doc 2>/dev/null || true

if [ -d /etc/veilbridge ]; then
	echo "veilbridge: kept /etc/veilbridge (VPN keys and settings)."
	echo "  Remove it yourself if you are done: rm -rf /etc/veilbridge"
fi

exit 0
