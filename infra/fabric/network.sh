#!/bin/sh
# Fabric tool wrapper. The Go lifecycle command supplies all instance inputs.
set -eu
umask 077
cd "$(dirname "$0")/../.."
repo=$PWD
case "$(uname -s)" in Darwin) platform=darwin-arm64 ;; Linux) platform=linux-arm64 ;; *) exit 1 ;; esac
tools="$repo/.local/fabric-tools/3.1.5-$platform"
: "${FABRIC_INSTANCE:?instance directory is required}"
action=$1
shift
set -a
. "$FABRIC_INSTANCE/network.env"
set +a
channel=authchannel

compose() {
    docker compose --env-file "$FABRIC_INSTANCE/network.env" -f "$repo/infra/fabric/compose.yaml" "$@"
}

peer_cli() {
    org=$1
    user=$2
    shift 2
    case "$org" in a) port=$FABRIC_PEER_A ;; b) port=$FABRIC_PEER_B ;; c) port=$FABRIC_PEER_C ;; *) return 2 ;; esac
    home_org="$FABRIC_INSTANCE/crypto/peerOrganizations/$org.local"
    FABRIC_CFG_PATH="$tools/config"         CORE_PEER_ADDRESS="127.0.0.1:$port"         CORE_PEER_LOCALMSPID="$(printf '%s' "$org" | tr '[:lower:]' '[:upper:]')Msp"         CORE_PEER_MSPCONFIGPATH="$home_org/users/$user@$org.local/msp"         CORE_PEER_TLS_ENABLED=true         CORE_PEER_TLS_ROOTCERT_FILE="$home_org/peers/peer-$org.$org.local/tls/ca.crt"         CORE_PEER_CLIENT_CONNTIMEOUT=3s FABRIC_LOGGING_SPEC=warning "$tools/bin/peer" "$@"
}

orderer_admin() {
    org=$1
    shift
    case "$org" in a) port=$FABRIC_ADMIN_A ;; b) port=$FABRIC_ADMIN_B ;; c) port=$FABRIC_ADMIN_C ;;
        d) port=$FABRIC_ADMIN_D ;; *) return 2 ;;
    esac
    tls="$FABRIC_INSTANCE/crypto/ordererOrganizations/o$org.local/users/Admin@o$org.local/tls"
    "$tools/bin/osnadmin" channel "$@" -o "127.0.0.1:$port" --ca-file "$tls/ca.crt"         --client-cert "$tls/client.crt" --client-key "$tls/client.key"
}

join() {
    for org in a b c d; do
        i=0
        until orderer_admin "$org" list --channelID "$channel" > "$FABRIC_INSTANCE/orderer-$org.json" 2> "$FABRIC_INSTANCE/orderer-$org.info.log" &&
                grep -q '"consensusRelation": "consenter"' "$FABRIC_INSTANCE/orderer-$org.json"; do
            if [ "$i" -ge 20 ]; then
                cat "$FABRIC_INSTANCE/orderer-$org.join.log" "$FABRIC_INSTANCE/orderer-$org.json" "$FABRIC_INSTANCE/orderer-$org.info.log" >&2
                return 1
            fi
            orderer_admin "$org" join --channelID "$channel" --config-block "$FABRIC_INSTANCE/genesis.pb" > "$FABRIC_INSTANCE/orderer-$org.join.log" 2>&1 || true
            i=$((i+1))
            sleep 1
        done
    done
    for org in a b c; do
        i=0
        until peer_cli "$org" Admin channel getinfo -c "$channel" > "$FABRIC_INSTANCE/peer-$org.info.log" 2>&1; do
            if [ "$i" -ge 20 ]; then
                cat "$FABRIC_INSTANCE/peer-$org.join.log" "$FABRIC_INSTANCE/peer-$org.info.log" >&2
                return 1
            fi
            peer_cli "$org" Admin channel join -b "$FABRIC_INSTANCE/genesis.pb" > "$FABRIC_INSTANCE/peer-$org.join.log" 2>&1 || true
            i=$((i+1))
            sleep 1
        done
    done
}

case "$action" in
    init)
        if [ ! -f "$FABRIC_INSTANCE/genesis.pb" ]; then
            sh infra/fabric/channel.sh crypto > "$FABRIC_INSTANCE/cryptogen.yaml"
            sh infra/fabric/channel.sh config > "$FABRIC_INSTANCE/configtx.yaml"
            if [ ! -d "$FABRIC_INSTANCE/crypto" ]; then
                stage=$(mktemp -d "$FABRIC_INSTANCE/.crypto.XXXXXX")
                trap 'rm -rf "$stage"' EXIT
                "$tools/bin/cryptogen" generate --config="$FABRIC_INSTANCE/cryptogen.yaml" --output="$stage"
                mv "$stage" "$FABRIC_INSTANCE/crypto"
                trap - EXIT
            fi
            FABRIC_CFG_PATH="$FABRIC_INSTANCE" "$tools/bin/configtxgen" -profile Authorization -channelID "$channel" -outputBlock "$FABRIC_INSTANCE/genesis.tmp"
            mv "$FABRIC_INSTANCE/genesis.tmp" "$FABRIC_INSTANCE/genesis.pb"
        fi
        ;;
    up) compose up -d --wait --wait-timeout 45 peer-a peer-b peer-c orderer-a orderer-b orderer-c orderer-d && join ;;
    compose) compose "$@" ;;
    peer) peer_cli "$@" ;;
    *) echo 'usage: network.sh {init|up|compose|peer}' >&2; exit 2 ;;
esac
