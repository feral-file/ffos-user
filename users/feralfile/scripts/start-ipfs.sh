#!/bin/bash
# Starts the device's IPFS node (feral-ipfs.service): Kubo, configured to find
# and check works by content address and to do nothing else. Design: docs/ipfs.md.
#
# The configuration is written on every start, so the image owns it and an OTA
# changes it. The repository is a disposable cache (the lasting copies are in
# feral-controld's offline store), so one this Kubo cannot open is thrown away
# rather than migrated: a migration can need the network.
set -euo pipefail

IPFS="${FF_IPFS_BIN:-/usr/bin/ipfs}"
export IPFS_PATH="${FF_IPFS_REPO:-/home/feralfile/.cache/feral-ipfs}"
SOCKET="${FF_IPFS_SOCKET:-${RUNTIME_DIRECTORY:?}/api.sock}"

if ! grep -qx "$("$IPFS" version --repo 2>/dev/null)" "$IPFS_PATH/version" 2>/dev/null ||
  ! "$IPFS" config show >/dev/null 2>&1; then
  rm -rf -- "$IPFS_PATH"
  "$IPFS" init --empty-repo >/dev/null
fi
rm -f -- "$SOCKET" "$IPFS_PATH/api"

# set <key> <json>
set_json() { "$IPFS" config --json "$1" "$2"; }

# Nothing listens: the API is a socket only this user can open, there is no
# gateway, and peers are dialed, never accepted.
set_json Addresses "{\"API\":[\"/unix/$SOCKET\"],\"Gateway\":[],\"Swarm\":[],\"Announce\":[],\"AppendAnnounce\":[],\"NoAnnounce\":[]}"
# Nothing is served or announced: the FF1 is not a server on a home network.
set_json Bitswap.ServerEnabled false
set_json Provide.Enabled false
set_json Swarm.RelayClient.Enabled false
set_json Swarm.RelayService.Enabled false
set_json Swarm.DisableNatPortMap true
set_json AutoNAT.ServiceMode '"disabled"'
set_json AutoTLS.Enabled false
set_json Discovery.MDNS.Enabled false
set_json Pubsub.Enabled false

# Works come from peers only. No gateway is asked, whoever runs it.
set_json HTTPRetrieval.Enabled false

# Two independent ways to learn who holds a work: the DHT, which nobody runs,
# and the public index. The lists live here; nothing is fetched at run time.
# Kubo also saves peers it has met and rejoins through them.
set_json AutoConf.Enabled false
set_json Routing.Type '"autoclient"'
set_json Routing.DelegatedRouters '["https://cid.contact/routing/v1/providers"]'
set_json Ipns.DelegatedPublishers '[]'
set_json DNS.Resolvers '{}'
set_json Bootstrap '[
  "/dnsaddr/bootstrap.libp2p.io/p2p/QmNnooDu7bfjPFoTZYxMNLWUQJyrVwtbZg5gBMjTezGAJN",
  "/dnsaddr/bootstrap.libp2p.io/p2p/QmQCU2EcMqAqQPR2i9bChDtGNJchTbq5TbXJJ16u19uLTa",
  "/dnsaddr/bootstrap.libp2p.io/p2p/QmbLHAnMoJPWSCR5Zhtx6BHJX9KiKNN6tpvbUcqanj75Nb",
  "/dnsaddr/bootstrap.libp2p.io/p2p/QmcZf59bWwK5XFi76CZX8cbJ4BhTzzA3gU1ZjYZcYW3dwt",
  "/dnsaddr/va1.bootstrap.libp2p.io/p2p/12D3KooWKnDdG3iXw9eTFijk3EWSunZcFi54Zka4wmtqtt6rPxc8",
  "/ip4/104.131.131.82/tcp/4001/p2p/QmaCpDMGvV2BGHeYERUEnRQAwe3N8SzbUtfsmvsqQLuvuJ",
  "/ip4/104.131.131.82/udp/4001/quic-v1/p2p/QmaCpDMGvV2BGHeYERUEnRQAwe3N8SzbUtfsmvsqQLuvuJ"
]'

# Private addresses are never dialed: a holder's address is untrusted, and one
# naming 192.168.1.1 must not aim the device at its owner's router.
set_json Swarm.AddrFilters '[
  "/ip4/0.0.0.0/ipcidr/8", "/ip4/10.0.0.0/ipcidr/8", "/ip4/100.64.0.0/ipcidr/10", "/ip4/127.0.0.0/ipcidr/8",
  "/ip4/169.254.0.0/ipcidr/16", "/ip4/172.16.0.0/ipcidr/12", "/ip4/192.0.0.0/ipcidr/24",
  "/ip4/192.0.2.0/ipcidr/24", "/ip4/192.168.0.0/ipcidr/16", "/ip4/198.18.0.0/ipcidr/15",
  "/ip4/198.51.100.0/ipcidr/24", "/ip4/203.0.113.0/ipcidr/24", "/ip4/224.0.0.0/ipcidr/4",
  "/ip4/240.0.0.0/ipcidr/4", "/ip6/::/ipcidr/3", "/ip6/::1/ipcidr/128",
  "/ip6/100::/ipcidr/64", "/ip6/2001:2::/ipcidr/48", "/ip6/2001:db8::/ipcidr/32",
  "/ip6/fc00::/ipcidr/7", "/ip6/fe80::/ipcidr/10"
]'

# A home router's connection table is small. The connection manager only trims
# after the fact (the office FF1 reached 270 against a mark of 80), so the
# resource manager holds the hard limit.
set_json Swarm.ConnMgr '{"Type":"basic","LowWater":40,"HighWater":80,"GracePeriod":"20s"}'
set_json Swarm.ResourceMgr '{"Enabled":true,"MaxMemory":"256MB"}'
cat > "$IPFS_PATH/libp2p-resource-limit-overrides.json" <<'JSON'
{"System": {"Conns": 160, "ConnsOutbound": 160}}
JSON

# Kubo only: the offline store keeps what plays.
set_json Datastore.StorageMax '"5GB"'

exec "$IPFS" daemon --enable-gc --migrate=false
