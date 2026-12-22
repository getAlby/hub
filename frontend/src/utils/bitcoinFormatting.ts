import { BITCOIN_DISPLAY_FORMAT_BIP177 } from "src/constants";
import { BitcoinDisplayFormat } from "src/types";

/**
 * Utility function to format Bitcoin amounts as a string
 * @param amountMsat - Amount in millisatoshis
 * @param displayFormat - Display format (required)
 * @param showSymbol - Whether to show the symbol/unit
 * @param roundUp - Round up to the next whole sat instead of down. Use for amounts spent, so a sub-sat payment shows as 1 sat rather than 0
 */
export function formatBitcoinAmount(
  amountMsat: number,
  displayFormat: BitcoinDisplayFormat,
  showSymbol: boolean = true,
  roundUp: boolean = false
): string {
  const sats = convertMsatToSat(amountMsat, roundUp);
  const formattedNumber = new Intl.NumberFormat().format(sats);

  if (!showSymbol) {
    return formattedNumber;
  }

  if (displayFormat === BITCOIN_DISPLAY_FORMAT_BIP177) {
    return `₿${formattedNumber}`;
  } else {
    return `${formattedNumber} sats`;
  }
}

/**
 * Utility function to convert millisatoshis to whole satoshis
 * @param amountMsat - Amount in millisatoshis
 * @param roundUp - Round up to the next whole sat instead of down. Use for amounts spent, so a sub-sat payment counts as 1 sat rather than 0
 */
export function convertMsatToSat(
  amountMsat: number,
  roundUp: boolean = false
): number {
  return roundUp ? Math.ceil(amountMsat / 1000) : Math.floor(amountMsat / 1000);
}
