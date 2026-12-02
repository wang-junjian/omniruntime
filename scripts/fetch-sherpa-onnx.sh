#!/usr/bin/env bash
set -euo pipefail

ROOT_DIR="$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")/.." && pwd)"
SHERPA_VERSION="2.0.3"
SHERPA_SHA256="14afb4ed15dc4f376c69be5a795039824e47f5ffcfc2488556f796ecaf420d07"
SHERPA_PACKAGE="sherpa-onnx-v${SHERPA_VERSION}-osx-arm64-shared.tar.bz2"
SHERPA_URL="https://github.com/k2-fsa/sherpa-onnx/releases/download/v${SHERPA_VERSION}/${SHERPA_PACKAGE}"
DEST_DIR="${1:-$ROOT_DIR/third_party/sherpa-onnx}"

check_tts_symbols() {
  local library="$1" symbols symbol
  symbols="$(nm -gU "$library")"
  for symbol in \
    SherpaOnnxCreateOfflineTts \
    SherpaOnnxDestroyOfflineTts \
    SherpaOnnxOfflineTtsGenerateWithConfig \
    SherpaOnnxDestroyOfflineTtsGeneratedAudio \
    SherpaOnnxOfflineTtsSampleRate \
    SherpaOnnxOfflineTtsNumSpeakers; do
    if ! grep -q "$symbol" <<<"$symbols"; then
      printf 'sherpa-onnx 动态库缺少 TTS 符号: %s\n' "$symbol" >&2
      return 1
    fi
  done
}

if [[ -f "$DEST_DIR/include/sherpa-onnx/c-api/c-api.h" && -f "$DEST_DIR/lib/libsherpa-onnx-c-api.dylib" && -f "$DEST_DIR/.omniruntime-sherpa-package" ]]; then
  read -r INSTALLED_PACKAGE < "$DEST_DIR/.omniruntime-sherpa-package"
  if [[ "$INSTALLED_PACKAGE" == "$SHERPA_PACKAGE" ]]; then
    check_tts_symbols "$DEST_DIR/lib/libsherpa-onnx-c-api.dylib"
    printf 'sherpa-onnx 完整 shared 包已存在于 %s\n' "$DEST_DIR"
    exit 0
  fi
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
EXTRACTED="$TMP_DIR/sherpa-onnx-v${SHERPA_VERSION}-osx-arm64-shared"
if [[ ! -f "$EXTRACTED/include/sherpa-onnx/c-api/c-api.h" || ! -f "$EXTRACTED/lib/libsherpa-onnx-c-api.dylib" ]]; then
  printf '解压包缺少 C API 头文件或动态库\n' >&2
  exit 1
fi
check_tts_symbols "$EXTRACTED/lib/libsherpa-onnx-c-api.dylib"
mv "$EXTRACTED" "$DEST_DIR"
printf '%s\n' "$SHERPA_PACKAGE" > "$DEST_DIR/.omniruntime-sherpa-package"
printf 'sherpa-onnx v%s 准备完成: %s\n' "$SHERPA_VERSION" "$DEST_DIR"
