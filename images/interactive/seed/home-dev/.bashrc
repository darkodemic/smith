# Seeded by smith; safe to edit.
export PATH="$HOME/.local/share/mise/shims:$HOME/.local/bin:/usr/local/bin:/usr/bin:/bin"
export LANG=C.UTF-8
if command -v mise >/dev/null 2>&1; then
  eval "$(mise activate bash)"
fi
