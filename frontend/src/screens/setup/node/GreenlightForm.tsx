import { wordlist } from "@scure/bip39/wordlists/english.js";
import { useEffect } from "react";
import { useNavigate, useSearchParams } from "react-router";
import useSetupStore from "src/state/SetupStore";

import * as bip39 from "@scure/bip39";
import Loading from "src/components/Loading";

// Greenlight setup: like LDK, the hub generates the mnemonic; the node is
// registered on first start (needs GREENLIGHT_ENABLED and a developer
// certificate on the server).
export function GreenlightForm() {
  const navigate = useNavigate();
  const [searchParams] = useSearchParams();

  // No configuration needed, automatically proceed with the next step
  useEffect(() => {
    // only generate a mnemonic if one is not already imported
    if (!useSetupStore.getState().nodeInfo.mnemonic) {
      useSetupStore.getState().updateNodeInfo({
        mnemonic: bip39.generateMnemonic(wordlist, 128),
      });
    }
    useSetupStore.getState().updateNodeInfo({
      backendType: "GREENLIGHT",
    });
    navigate("/setup/security", {
      replace: true,
    });
  }, [navigate, searchParams]);

  return (
    <>
      <title>Loading... · Alby Hub</title>
      <Loading />
    </>
  );
}
