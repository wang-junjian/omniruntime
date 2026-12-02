#!/usr/bin/env bash
set -euo pipefail

ROOT_DIR="$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")/.." && pwd)"
SHERPA_DIR="${1:-$ROOT_DIR/third_party/sherpa-onnx}"
OUT_DIR="${2:-$ROOT_DIR/bin}"

if [[ ! -f "$SHERPA_DIR/include/sherpa-onnx/c-api/c-api.h" || ! -d "$SHERPA_DIR/lib" ]]; then
  printf '缺少 sherpa-onnx 头文件或库目录。请先运行 scripts/fetch-sherpa-onnx.sh\n' >&2
  exit 1
fi
SHERPA_DIR="$(cd -- "$SHERPA_DIR" && pwd -P)"
LIBRARY="$SHERPA_DIR/lib/libsherpa-onnx-c-api.dylib"
if [[ ! -f "$LIBRARY" ]]; then
  printf '缺少 sherpa-onnx C API 动态库: %s\n' "$LIBRARY" >&2
  exit 1
fi
SYMBOLS="$(nm -gU "$LIBRARY")"
for SYMBOL in \
  SherpaOnnxCreateOfflineTts \
  SherpaOnnxDestroyOfflineTts \
  SherpaOnnxOfflineTtsGenerateWithConfig \
  SherpaOnnxDestroyOfflineTtsGeneratedAudio \
  SherpaOnnxOfflineTtsSampleRate \
  SherpaOnnxOfflineTtsNumSpeakers; do
  if ! grep -q "$SYMBOL" <<<"$SYMBOLS"; then
    printf 'sherpa-onnx 动态库缺少 TTS 符号: %s\n' "$SYMBOL" >&2
    exit 1
  fi
done
mkdir -p "$OUT_DIR"
OUT_DIR="$(cd -- "$OUT_DIR" && pwd -P)"

export CGO_ENABLED=1
export CGO_CFLAGS="-I$SHERPA_DIR/include ${CGO_CFLAGS:-}"
export CGO_LDFLAGS="-L$SHERPA_DIR/lib -Wl,-rpath,$SHERPA_DIR/lib ${CGO_LDFLAGS:-}"

printf '构建真实 ONNX worker（sherpa_onnx && cgo）\n'
(
  cd "$ROOT_DIR"
  go build -tags 'sherpa_onnx cgo' -o "$OUT_DIR/omniruntime-worker" ./cmd/omniruntime-worker
)
printf '真实 worker 已构建到 %s/omniruntime-worker\n' "$OUT_DIR"
printf '运行时 rpath: %s/lib\n' "$SHERPA_DIR"
