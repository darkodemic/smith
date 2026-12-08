# Seeded by smith; safe to edit.
if command -v mise >/dev/null 2>&1; then
  eval "$(mise activate zsh)"
fi
autoload -Uz compinit && compinit -u
PROMPT='%n@smith:%~ %# '
