export type Bip21Data = {
  address: string;
  amountSat?: number;
  label?: string;
  message?: string;
  lightning?: string; // BOLT11 invoice
};

// The amount must be a plain decimal with at most 8 decimal places, so it
// is always a whole number of sats. Anything else (negative, infinite,
// non-numeric, trailing junk, sub-sat precision) makes the URI invalid,
// same as an unsupported req- parameter. Zero is rejected too: it cannot
// be sent, so prefilling it would only look like a broken form.
function parseAmountSat(amountBtc: string): number {
  const match = /^(\d*)(?:\.(\d{1,8}))?$/.exec(amountBtc);
  if (!match || (!match[1] && !match[2])) {
    throw new Error(`Invalid BIP21 URI: invalid amount "${amountBtc}"`);
  }
  const whole = BigInt(match[1] || "0");
  const fraction = BigInt((match[2] || "").padEnd(8, "0"));
  const amountSat = whole * 100_000_000n + fraction;
  if (amountSat <= 0n || amountSat > 2_100_000_000_000_000n) {
    throw new Error(`Invalid BIP21 URI: invalid amount "${amountBtc}"`);
  }
  return Number(amountSat);
}

export function parseBip21(uri: string): Bip21Data {
  // Strip the bitcoin: scheme (handles bitcoin:, bitcoin://, BITCOIN:, etc.)
  const withoutScheme = uri.replace(/^bitcoin:\/?\/?/i, "");
  if (!withoutScheme) {
    throw new Error("Invalid BIP21 URI: missing address");
  }

  const separatorIndex = withoutScheme.indexOf("?");
  const address =
    separatorIndex >= 0
      ? withoutScheme.slice(0, separatorIndex)
      : withoutScheme;

  const result: Bip21Data = { address };

  if (separatorIndex >= 0) {
    const rawParams = new URLSearchParams(
      withoutScheme.slice(separatorIndex + 1)
    );
    // BIP-21 query parameter keys are case-insensitive
    const params = new Map<string, string>();
    for (const [key, value] of rawParams) {
      const lower = key.toLowerCase();
      // BIP-21: "req-" parameters are required; if the client does not
      // support them the entire URI must be considered invalid.
      // We currently do not support any req-* parameters.
      if (lower.startsWith("req-")) {
        throw new Error(
          `Invalid BIP21 URI: unsupported required parameter "${key}"`
        );
      }
      if (!params.has(lower)) {
        params.set(lower, value);
      }
    }

    const amountBtc = params.get("amount");
    if (amountBtc !== undefined) {
      result.amountSat = parseAmountSat(amountBtc);
    }

    const label = params.get("label");
    if (label) {
      result.label = label;
    }

    const message = params.get("message");
    if (message) {
      result.message = message;
    }

    const lightning = params.get("lightning");
    if (lightning) {
      result.lightning = lightning;
    }
  }

  return result;
}
