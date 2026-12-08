#!/usr/bin/env bash
# Spike 11 (ADR-0037), step 1: fetch the official Ubuntu 26.04 cloud image and
# prove its provenance the way the lock file will later pin it: the SHA256SUMS
# list is verified against its detached GPG signature with the Ubuntu cloud
# image signing key (fingerprint pinned below, checked after the keyserver
# fetch), then the image against the list. The keyring is scratch, the
# operator's GnuPG home is not touched. Files land in CACHE (default
# ~/.cache/smith-vm-spike) and are reused when present.
set -eu
CACHE=${CACHE:-$HOME/.cache/smith-vm-spike}
RELEASE=${RELEASE:-26.04}
SERIAL=${SERIAL:-release}
BASE="https://cloud-images.ubuntu.com/releases/${RELEASE}/${SERIAL}"
IMG="ubuntu-${RELEASE}-server-cloudimg-amd64.img"
# "UEC Image Automatic Signing Key <cdimage@ubuntu.com>", the key that signs
# SHA256SUMS on cloud-images.ubuntu.com.
KEY_FPR=${KEY_FPR:-D2EB44626FDDC30B513D5BB71A5D6C4C7DB87C81}
KEYSERVER=${KEYSERVER:-hkps://keyserver.ubuntu.com}

mkdir -p "$CACHE"
cd "$CACHE"
for f in SHA256SUMS SHA256SUMS.gpg "$IMG"; do
  if [ -s "$f" ]; then echo "have   $f ($(stat -c %s "$f") bytes)"; continue; fi
  echo "fetch  $BASE/$f"
  curl -fsSL --retry 3 -C - -o "$f" "$BASE/$f"
done

G=$(mktemp -d "${TMPDIR:-/tmp}/smith-spike11-gnupg.XXXXXX")
chmod 0700 "$G"
trap 'rm -rf "$G"' EXIT
export GNUPGHOME="$G"
gpg -q --batch --keyserver "$KEYSERVER" --recv-keys "$KEY_FPR" 2>/dev/null \
  || gpg -q --batch --keyserver hkps://keys.openpgp.org --recv-keys "$KEY_FPR"
got=$(gpg --batch --with-colons --fingerprint "$KEY_FPR" | awk -F: '$1=="fpr"{print $10; exit}')
[ "$got" = "$KEY_FPR" ] || { echo "key fingerprint mismatch: $got" >&2; exit 1; }
gpg -q --batch --verify SHA256SUMS.gpg SHA256SUMS 2>"$G/verify.log" \
  || { cat "$G/verify.log" >&2; echo "GPG verification of SHA256SUMS failed" >&2; exit 1; }
echo "gpg    SHA256SUMS signed by $KEY_FPR"
grep -E " \*?${IMG}\$" SHA256SUMS | sed 's/\*//' | sha256sum -c - --quiet
echo "sha256 $IMG matches SHA256SUMS"
qemu-img info "$IMG" 2>/dev/null | grep -E 'file format|virtual size|disk size' || echo "qemu-img missing; image format not inspected"
echo "image  $CACHE/$IMG"
