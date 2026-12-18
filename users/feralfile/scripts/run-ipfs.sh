#!/bin/bash
# Starts feral-ipfs: a Kubo node that only fetches. controld is its one client,
# over a unix socket. The settings are the ones measured on a device (Kubo
# 0.43.2); a key another version does not know makes `ipfs config` fail, which
# stops the service rather than starting a node nobody checked.
set -euo pipefail

export IPFS_PATH="${IPFS_PATH:-/home/feralfile/.cache/feral-ipfs}"
export IPFS_TELEMETRY=off
API_SOCKET="${FERAL_IPFS_SOCKET:-/run/user/1000/feral-ipfs.sock}"

# Whatever this node holds is a cache: the offline store keeps the lasting copy.
if [ ! -f "$IPFS_PATH/config" ]; then
    /usr/bin/ipfs init --profile server >/dev/null
fi
rm -f "$API_SOCKET"

set_json() { /usr/bin/ipfs config --json "$1" "$2" >/dev/null; }

# No config host, no gateway, nothing listening, nothing announced.
set_json AutoConf.Enabled false
set_json AutoTLS.Enabled false
set_json Bootstrap '["/dnsaddr/bootstrap.libp2p.io/p2p/QmNnooDu7bfjPFoTZYxMNLWUQJyrVwtbZg5gBMjTezGAJN","/dnsaddr/bootstrap.libp2p.io/p2p/QmQCU2EcMqAqQPR2i9bChDtGNJchTbq5TbXJJ16u19uLTa","/dnsaddr/bootstrap.libp2p.io/p2p/QmbLHAnMoJPWSCR5Zhtx6BHJX9KiKNN6tpvbUcqanj75Nb","/dnsaddr/bootstrap.libp2p.io/p2p/QmcZf59bWwK5XFi76CZX8cbJ4BhTzzA3gU1ZjYZcYW3dwt","/ip4/104.131.131.82/tcp/4001/p2p/QmaCpDMGvV2BGHeYERUEnRQAwe3N8SzbUtfsmvsqQLuvuJ"]'
set_json DNS.Resolvers '{}'
set_json Ipns.DelegatedPublishers '[]'
set_json Routing.Type '"autoclient"'
set_json Routing.DelegatedRouters '["https://cid.contact/routing/v1/providers"]'
set_json Addresses.API "\"/unix${API_SOCKET}\""
set_json Addresses.Gateway '[]'
set_json Addresses.Swarm '[]'
set_json Provide.Enabled false
set_json Bitswap.ServerEnabled false
set_json HTTPRetrieval.Enabled true
set_json Discovery.MDNS.Enabled false
set_json Swarm.DisableNatPortMap true
set_json Swarm.RelayService.Enabled false
set_json Swarm.RelayClient.Enabled false
set_json Swarm.EnableHolePunching false
set_json AutoNAT.ServiceMode '"disabled"'
# Fewer connections than the 96 measured: the latency spikes on the router came
# with the peak of 92 open connections.
set_json Swarm.ConnMgr '{"Type":"basic","LowWater":10,"HighWater":20,"GracePeriod":"20s"}'
set_json Swarm.ResourceMgr.MaxMemory '"128MB"'
set_json Datastore.StorageMax '"4GB"'
cat >"$IPFS_PATH/libp2p-resource-limit-overrides.json" <<'JSON'
{"System":{"Conns":48,"ConnsInbound":32,"ConnsOutbound":48,"FD":128}}
JSON

exec /usr/bin/ipfs daemon --enable-gc
