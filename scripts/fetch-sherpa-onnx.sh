#!/usr/bin/env bash
set -euo pipefail

ROOT_DIR="$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")/.." && pwd)"
SHERPA_VERSION="2.0.3"
SHERPA_SHA256="611aee84500fbc8a1295c05c15afeefa74380602ddc1a212e8a703cfe76981fd"
SHERPA_PACKAGE="sherpa-onnx-v${SHERPA_VERSION}-osx-arm64-shared-no-tts.tar.bz2"
SHERPA_URL="https://github.com/k2-fsa/sherpa-onnx/releases/download/v${SHERPA_VERSION}/${SHERPA_PACKAGE}"
DEST_DIR="${1:-$ROOT_DIR/third_party/sherpa-onnx}"

if [[ -f "$DEST_DIR/include/sherpa-onnx/c-api/c-api.h" && -f "$DEST_DIR/lib/libsherpa-onnx-c-api.dylib" ]]; then
  printf 'sherpa-onnx 已存在于 %s\n' "$DEST_DIR"
  exit 0
fi

DEST_PARENT="$(dirname -- "$DEST_DIR")"
mkdir -p "$DEST_PARENT"
TMP_DIR="$(mktemp -d "$DEST_PARENT/.sherpa-onnx-download.XXXXXX")"
trap 'rm -rf "$TMP_DIR"' EXIT

printf '下载 %s\n' "$SHERPA_URL"
rm -rf "$DEST_DIR"
curl -fL --retry 3 -o "$TMP_DIR/$SHERPA_PACKAGE" "$SHERPA_URL"
printf '%s  %s\n' "$SHERPA_SHA256" "$TMP_DIR/$SHERPA_PACKAGE" | shasum -a 256 -c -

printf '解压并校验完整包\n'
tar -xjf "$TMP_DIR/$SHERPA_PACKAGE" -C "$TMP_DIR"
EXTRACTED="$TMP_DIR/sherpa-onnx-v${SHERPA_VERSION}-osx-arm64-shared-no-tts"
if [[ ! -f "$EXTRACTED/include/sherpa-onnx/c-api/c-api.h" || ! -f "$EXTRACTED/lib/libsherpa-onnx-c-api.dylib" ]]; then
  printf '解压包缺少 C API 头文件或动态库\n' >&2
  exit 1
fi
mv "$EXTRACTED" "$DEST_DIR"
printf 'sherpa-onnx v%s 准备完成: %s\n' "$SHERPA_VERSION" "$DEST_DIR"
