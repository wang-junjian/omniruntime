#!/usr/bin/env bash
set -euo pipefail

ROOT_DIR="$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")/.." && pwd)"
LLAMA_TAG="b13007"
LLAMA_COMMIT="8f50b1db9a53059029f35bb6ae0084c01cee7b0b"
LLAMA_PACKAGE="llama-b13007-bin-macos-arm64.tar.gz"
LLAMA_SIZE="17078784"
LLAMA_SHA256="0b1f700ab0f40d4f147078c601a772503c4b70c02e93bff38b697917c6bbb60d"
LLAMA_URL="https://github.com/ggml-org/llama.cpp/releases/download/${LLAMA_TAG}/${LLAMA_PACKAGE}"
DEST_DIR="${1:-$ROOT_DIR/third_party/llama.cpp}"
MARKER="$DEST_DIR/.omniruntime-llama-package"

if [[ "$(uname -s)" != "Darwin" || "$(uname -m)" != "arm64" ]]; then
  printf 'llama.cpp %s 固定归档仅支持 macOS arm64。\n' "$LLAMA_TAG" >&2
  exit 2
fi
if [[ -x "$DEST_DIR/llama-server" && -f "$MARKER" ]]; then
  read -r installed <"$MARKER"
  if [[ "$installed" == "$LLAMA_PACKAGE" && "$(find "$DEST_DIR" -name '*.dylib' -print -quit)" ]]; then
    printf 'llama.cpp %s 已存在于 %s\n' "$LLAMA_TAG" "$DEST_DIR"
    exit 0
  fi
fi

DEST_PARENT="$(dirname -- "$DEST_DIR")"
mkdir -p "$DEST_PARENT"
TMP_DIR="$(mktemp -d "$DEST_PARENT/.llama-cpp-download.XXXXXX")"
trap 'rm -rf "$TMP_DIR"' EXIT

printf '下载 %s\n' "$LLAMA_URL"
curl -fL --retry 3 -o "$TMP_DIR/$LLAMA_PACKAGE" "$LLAMA_URL"
ACTUAL_SIZE="$(stat -f%z "$TMP_DIR/$LLAMA_PACKAGE")"
if [[ "$ACTUAL_SIZE" != "$LLAMA_SIZE" ]]; then
  printf 'llama.cpp 归档大小不匹配: %s，期望 %s\n' "$ACTUAL_SIZE" "$LLAMA_SIZE" >&2
  exit 1
fi
printf '%s  %s\n' "$LLAMA_SHA256" "$TMP_DIR/$LLAMA_PACKAGE" | shasum -a 256 -c -

tar -tzf "$TMP_DIR/$LLAMA_PACKAGE" | while IFS= read -r entry; do
  case "$entry" in
    llama-b13007|llama-b13007/*) ;;
    *) printf 'llama.cpp 归档包含未声明根路径: %s\n' "$entry" >&2; exit 1 ;;
  esac
done
tar -xzf "$TMP_DIR/$LLAMA_PACKAGE" -C "$TMP_DIR"
EXTRACTED="$TMP_DIR/llama-b13007"
if [[ ! -f "$EXTRACTED/llama-server" || ! -x "$EXTRACTED/llama-server" ]]; then
  printf 'llama.cpp 归档缺少可执行 llama-server。\n' >&2
  exit 1
fi
if [[ -z "$(find "$EXTRACTED" -name '*.dylib' -print -quit)" ]]; then
  printf 'llama.cpp 归档缺少同目录动态库。\n' >&2
  exit 1
fi
VERSION_OUTPUT="$(env -i PATH=/usr/bin:/bin DYLD_LIBRARY_PATH="$EXTRACTED" "$EXTRACTED/llama-server" --version 2>&1)"
if [[ "$VERSION_OUTPUT" != *"13007"* || "$VERSION_OUTPUT" != *"${LLAMA_COMMIT:0:8}"* ]]; then
  printf 'llama-server 版本不符合 %s / %s: %s\n' "$LLAMA_TAG" "$LLAMA_COMMIT" "$VERSION_OUTPUT" >&2
  exit 1
fi

rm -rf "$DEST_DIR"
mv "$EXTRACTED" "$DEST_DIR"
printf '%s\n' "$LLAMA_PACKAGE" >"$MARKER"
printf 'llama.cpp %s（%s）准备完成: %s\n' "$LLAMA_TAG" "$LLAMA_COMMIT" "$DEST_DIR"
