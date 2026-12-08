#!/usr/bin/env bash
# Spike 11 (ADR-0037), step 0: report what the host offers for an unprivileged
# QEMU/KVM guest with passt networking, virtiofs shares and a vsock relay.
# Read-only; prints one line per requirement and exits non-zero when a hard
# requirement is missing. Nothing here needs root. The packages named in the
# hints are the official Arch ones; Ubuntu and Fedora names differ.
set -u
rc=0
ok()   { printf 'ok    %-22s %s\n' "$1" "$2"; }
miss() { printf 'MISS  %-22s %s\n' "$1" "$2"; rc=1; }
warn() { printf 'warn  %-22s %s\n' "$1" "$2"; }

# virtiofsd is not on PATH on Arch (/usr/lib/virtiofsd) nor Fedora (/usr/libexec/virtiofsd).
VIRTIOFSD=${VIRTIOFSD:-$(command -v virtiofsd || ls /usr/lib/virtiofsd /usr/libexec/virtiofsd 2>/dev/null | head -1)}
if [ -n "$VIRTIOFSD" ] && [ -x "$VIRTIOFSD" ]; then ok virtiofsd "$VIRTIOFSD ($("$VIRTIOFSD" --version 2>&1 | head -1))"; else miss virtiofsd "pacman -S virtiofsd"; fi
for t in qemu-system-x86_64 qemu-img passt socat python3; do
  if p=$(command -v "$t" 2>/dev/null); then ok "$t" "$p ($("$t" -V 2>&1 | head -1 | cut -c1-60))"
  else case $t in
    qemu-system-x86_64) miss "$t" "pacman -S qemu-base";;
    qemu-img) miss "$t" "pacman -S qemu-img";;
    passt) miss "$t" "pacman -S passt";;
    socat) miss "$t" "pacman -S socat (vsock bridge on the host side)";;
    *) miss "$t" "";;
  esac; fi
done
if command -v cloud-localds >/dev/null 2>&1; then ok cloud-localds "$(command -v cloud-localds)"
elif command -v mkisofs >/dev/null 2>&1 || command -v genisoimage >/dev/null 2>&1 || command -v xorriso >/dev/null 2>&1; then
  ok seed-iso "cloud-localds missing, an ISO tool is present (fallback in 02-boot.sh)"
else miss cloud-localds "pacman -S cloud-utils cdrtools"; fi

if [ -r /dev/kvm ] && [ -w /dev/kvm ]; then ok /dev/kvm "$(stat -c '%U:%G %a' /dev/kvm)"; else miss /dev/kvm "user cannot open /dev/kvm ($(stat -c '%U:%G %a' /dev/kvm 2>&1))"; fi
if grep -q -E 'svm|vmx' /proc/cpuinfo; then ok cpu-virt "$(grep -c -E 'svm|vmx' /proc/cpuinfo) threads with virtualization"; else miss cpu-virt "no svm/vmx flag"; fi
if lsmod | grep -q -E '^kvm_(amd|intel)'; then ok kvm-module "$(lsmod | grep -o -E '^kvm_(amd|intel)')"; else warn kvm-module "not loaded"; fi

if [ -e /dev/vhost-vsock ]; then
  if [ -r /dev/vhost-vsock ] && [ -w /dev/vhost-vsock ]; then ok /dev/vhost-vsock "$(stat -c '%U:%G %a' /dev/vhost-vsock)"
  else warn /dev/vhost-vsock "exists ($(stat -c '%U:%G %a' /dev/vhost-vsock)) but this user cannot open it; add the user to group kvm (re-login) or run 02-boot.sh with VSOCK=0 to use the passt port forward instead"; fi
else warn /dev/vhost-vsock "missing; modprobe vhost_vsock needs root, or VSOCK=0"; fi
if lsmod | grep -q '^vhost_vsock'; then ok vhost_vsock "loaded"; else warn vhost_vsock "module not loaded (udev loads it on first open of /dev/vhost-vsock on most hosts)"; fi

if [ -r /proc/sys/user/max_user_namespaces ] && [ "$(cat /proc/sys/user/max_user_namespaces)" -gt 0 ]; then ok user-ns "max_user_namespaces=$(cat /proc/sys/user/max_user_namespaces) (virtiofsd --sandbox namespace)"; else warn user-ns "user namespaces disabled; virtiofsd needs --sandbox none"; fi
printf 'memory: %s available of %s\n' "$(free -g | awk '/^Mem/{print $7"G"}')" "$(free -g | awk '/^Mem/{print $2"G"}')"
exit $rc
