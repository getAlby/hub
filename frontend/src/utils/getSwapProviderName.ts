// e.g. https://api.boltz.exchange -> boltz.exchange
export function getSwapProviderName(swapApiUrl: string) {
  try {
    return new URL(swapApiUrl).host.replace(/^api\./, "");
  } catch {
    return swapApiUrl;
  }
}

// e.g. https://api.boltz.exchange -> https://boltz.exchange
export function getSwapProviderWebsiteUrl(swapApiUrl: string) {
  try {
    const url = new URL(swapApiUrl);
    return `${url.protocol}//${url.host.replace(/^api\./, "")}`;
  } catch {
    return swapApiUrl;
  }
}
