#!/usr/bin/env bash
# 用法：scripts/build.sh all | scripts/build.sh <插件目录名>...
# 目标平台默认 linux/amd64，可用 GOOS_TARGET / GOARCH_TARGET 覆盖。
set -euo pipefail

cd "$(dirname "${BASH_SOURCE[0]}")/.."

if [[ $# -eq 0 ]]; then
  echo "用法: $0 all | <插件目录名>..." >&2
  exit 2
fi

targets=()
for name in "$@"; do
  if [[ "${name}" == "all" ]]; then
    targets+=("all")
  else
    targets+=("plugins/${name}")
  fi
done

exec go run ./scripts/pack.go "${targets[@]}"
