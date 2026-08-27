#!/bin/sh
set -eu

if [ "$(id -u)" -ne 0 ]; then
  echo "Run as root: sudo ./install.sh" >&2
  exit 1
fi

for command in curl grep ping tar sha256sum systemctl; do
  if ! command -v "$command" >/dev/null 2>&1; then
    echo "Missing required command: $command" >&2
    exit 1
  fi
done

FRP_VERSION=${FRP_VERSION:-0.70.1}
KUZRELAY_VERSION=${KUZRELAY_VERSION:-1.4.0}
case "$(uname -m)" in
  x86_64|amd64)
    ARCH=amd64
    FRP_SHA256=333da23d1b9009d7c01638e9ba38cf4600f7d37d393f854e96ee1396adefa9a6
    ;;
  aarch64|arm64)
    ARCH=arm64
    FRP_SHA256=3990f396a9a490ee7f0e5f355287750ed41520064ed999eab443b5e9a78d773d
    ;;
  *)
    echo "Unsupported architecture: $(uname -m)" >&2
    exit 1
    ;;
esac

SOURCE_DIR=$(CDPATH= cd -- "$(dirname -- "$0")" && pwd)
TMP_DIR=$(mktemp -d)
trap 'rm -rf "$TMP_DIR"' EXIT INT TERM

LOCAL_BINARY="$SOURCE_DIR/dist/kuzrelay-linux-$ARCH"
if [ -f "$LOCAL_BINARY" ]; then
  install -m 755 "$LOCAL_BINARY" /usr/local/bin/kuzrelay.new
elif command -v go >/dev/null 2>&1; then
  (cd "$SOURCE_DIR" && CGO_ENABLED=0 GOOS=linux GOARCH="$ARCH" \
    go build -trimpath -ldflags='-s -w' -o "$TMP_DIR/kuzrelay" .)
  install -m 755 "$TMP_DIR/kuzrelay" /usr/local/bin/kuzrelay.new
else
  ASSET="kuzrelay-linux-$ARCH"
  RELEASE_URL="https://github.com/kuzoVS/kuzrelay/releases/download/v${KUZRELAY_VERSION}"
  curl -fsSL --retry 3 "$RELEASE_URL/$ASSET" -o "$TMP_DIR/$ASSET"
  curl -fsSL --retry 3 "$RELEASE_URL/SHA256SUMS" -o "$TMP_DIR/SHA256SUMS"
  grep "  $ASSET\$" "$TMP_DIR/SHA256SUMS" > "$TMP_DIR/$ASSET.sha256"
  (cd "$TMP_DIR" && sha256sum -c "$ASSET.sha256")
  install -m 755 "$TMP_DIR/$ASSET" /usr/local/bin/kuzrelay.new
fi
mv -f /usr/local/bin/kuzrelay.new /usr/local/bin/kuzrelay

ARCHIVE="frp_${FRP_VERSION}_linux_${ARCH}.tar.gz"
URL="https://github.com/fatedier/frp/releases/download/v${FRP_VERSION}/${ARCHIVE}"
curl -fsSL --retry 3 "$URL" -o "$TMP_DIR/$ARCHIVE"
printf '%s  %s\n' "$FRP_SHA256" "$TMP_DIR/$ARCHIVE" | sha256sum -c -
mkdir -p "$TMP_DIR/frp" /opt/frp
tar -xzf "$TMP_DIR/$ARCHIVE" -C "$TMP_DIR/frp" --strip-components=1
install -m 755 "$TMP_DIR/frp/frpc" /opt/frp/frpc.new
install -m 755 "$TMP_DIR/frp/frps" /opt/frp/frps.new
mv -f /opt/frp/frpc.new /opt/frp/frpc
mv -f /opt/frp/frps.new /opt/frp/frps

echo "Installed: $(kuzrelay --version), FRP $(/opt/frp/frpc --version)"
echo "Entry setup: kuzrelay api-init ENTRY_PUBLIC_IP"
if [ -d /etc/kuzrelay ]; then
  echo "Existing routes: run 'kuzrelay refresh --restart' once to apply updated transport settings"
fi
