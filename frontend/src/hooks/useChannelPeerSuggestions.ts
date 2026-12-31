import useSWR from "swr";

import React from "react";
import { useInfo } from "src/hooks/useInfo";
import { RecommendedChannelPeer } from "src/types";
import { swrFetcher } from "src/utils/swr";

// Alby's public suggestion catalog has no testnet entries, so the on-chain
// peer picker is empty on testnet. These are well-connected public testnet3
// nodes (mempool.space/testnet and 1ml.com/testnet, checked 2026-12-31; each
// had its port open). On-chain peers only: no LSPS1/LSPS2 seller is listed
// for testnet. Added only for the Greenlight backend.
const PEER_ICON =
  "data:image/svg+xml,%3Csvg xmlns='http://www.w3.org/2000/svg' viewBox='0 0 32 32'%3E%3Ccircle cx='16' cy='16' r='14' fill='%2364748b'/%3E%3C/svg%3E";

const TESTNET_ONCHAIN_PEERS: RecommendedChannelPeer[] = [
  {
    network: "testnet",
    paymentMethod: "onchain",
    name: "1ML.com node ALPHA (testnet)",
    image: PEER_ICON,
    minimumChannelSizeSat: 100000,
    maximumChannelSizeSat: 16000000,
    note: "Well-connected testnet peer (~830 channels).",
    description: "",
    publicChannelsAllowed: true,
    pubkey:
      "02312627fdf07fbdd7e5ddb136611bdde9b00d26821d14d94891395452f67af248",
    host: "66.109.24.42:9735",
  },
  {
    network: "testnet",
    paymentMethod: "onchain",
    name: "aranguren.org (testnet)",
    image: PEER_ICON,
    minimumChannelSizeSat: 500000,
    maximumChannelSizeSat: 16000000,
    note: "High-capacity testnet routing node (~900 channels). Requires >= 500k sat.",
    description: "",
    publicChannelsAllowed: true,
    pubkey:
      "038863cf8ab91046230f561cd5b386cbff8309fa02e3f0c3ed161a3aeb64a643b9",
    host: "203.132.94.196:9735",
  },
  {
    network: "testnet",
    paymentMethod: "onchain",
    name: "STRANGEIRON (testnet)",
    image: PEER_ICON,
    minimumChannelSizeSat: 100000,
    maximumChannelSizeSat: 16000000,
    note: "Testnet routing node (~210 channels).",
    description: "",
    publicChannelsAllowed: true,
    pubkey:
      "0225ff2ae6a3d9722b625072503c2f64f6eddb78d739379d2ee55a16b3b0ed0a17",
    host: "203.132.94.196:19735",
  },
  {
    network: "testnet",
    paymentMethod: "onchain",
    name: "testnet.coinbin.org (testnet)",
    image: PEER_ICON,
    minimumChannelSizeSat: 100000,
    maximumChannelSizeSat: 16000000,
    note: "Public testnet routing node (~32 channels).",
    description: "",
    publicChannelsAllowed: true,
    pubkey:
      "024422aef49e4ac025a7ffe238f5ce9b66b391f0df231a18d2649755cc960908d6",
    host: "45.94.168.5:9732",
  },
];

export function useChannelPeerSuggestions() {
  const { data: info } = useInfo();
  const isGreenlight = info?.backendType === "GREENLIGHT";
  const result = useSWR<RecommendedChannelPeer[]>(
    "/api/channels/suggestions",
    swrFetcher
  );
  const data = React.useMemo(() => {
    if (!result.data || !isGreenlight) {
      return result.data;
    }
    const knownPubkeys = new Set(
      result.data.map((peer) => peer.pubkey).filter(Boolean)
    );
    return [
      ...result.data,
      ...TESTNET_ONCHAIN_PEERS.filter((peer) => !knownPubkeys.has(peer.pubkey)),
    ];
  }, [result.data, isGreenlight]);
  return { ...result, data };
}
