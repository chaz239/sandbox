#!/usr/bin/env bash
# Moves /var/lib/sandbox onto a reflink-enabled XFS loop image, so per-VM
# rootfs copies (create, restore, fanout, fork, hibernate) are `cp --reflink`
# clones instead of full copies. Use on hosts whose root filesystem cannot
# reflink (e.g. ext4); the GCP fleet formats its data disk XFS directly.
#
# Idempotent. Existing data is copied in and the old directory is kept as
# /var/lib/sandbox.ext4-backup. Stops sandbox.service while migrating.
#
#   sudo bash scripts/setup-xfs-data.sh [image-path] [size]
set -euo pipefail

IMAGE="${1:-/srv/sandbox-data.xfs}"
SIZE="${2:-256G}"
DATA=/var/lib/sandbox
FSTAB_LINE="$IMAGE $DATA xfs loop,noatime,nofail 0 0"

[ "$(id -u)" = 0 ] || { echo "run as root" >&2; exit 1; }

if [ "$(findmnt -n -o FSTYPE "$DATA" 2>/dev/null)" = xfs ]; then
	echo "$DATA is already XFS:"
	xfs_info "$DATA" | grep -oE "reflink=[01]"
	exit 0
fi

command -v mkfs.xfs >/dev/null || apt-get install -y -qq xfsprogs
systemctl stop sandbox 2>/dev/null || true
if pgrep -x firecracker >/dev/null; then
	echo "firecracker processes still running; stop the server first" >&2
	exit 1
fi

if [ ! -e "$IMAGE" ]; then
	mkdir -p "$(dirname "$IMAGE")"
	truncate -s "$SIZE" "$IMAGE"
	chmod 600 "$IMAGE"
	mkfs.xfs -q -L sandboxdata -m reflink=1,crc=1 "$IMAGE"
fi

if [ -d "$DATA" ] && [ -n "$(ls -A "$DATA")" ]; then
	staging=$(mktemp -d)
	mount -o loop "$IMAGE" "$staging"
	rsync -aHAXS --numeric-ids "$DATA"/ "$staging"/
	umount "$staging"
	rmdir "$staging"
	mv "$DATA" "$DATA.ext4-backup"
fi
mkdir -p -m 0755 "$DATA"

grep -qF "$IMAGE $DATA " /etc/fstab || echo "$FSTAB_LINE" >>/etc/fstab
systemctl daemon-reload
mount "$DATA"
xfs_info "$DATA" | grep -q "reflink=1" || { echo "reflink not enabled on $DATA" >&2; exit 1; }
echo "$DATA is now XFS (reflink=1) on $IMAGE; old data kept at $DATA.ext4-backup"
systemctl start sandbox 2>/dev/null || true
