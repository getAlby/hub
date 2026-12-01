import { Invoice } from "@getalby/lightning-tools/bolt11";
import {
  AlertTriangleIcon,
  CircleAlertIcon,
  CircleCheckIcon,
  CircleHelpIcon,
  CircleXIcon,
  CopyIcon,
  ExternalLinkIcon,
} from "lucide-react";
import React from "react";
import { Link, useParams, useSearchParams } from "react-router";
import AppHeader from "src/components/AppHeader";
import ExternalLink from "src/components/ExternalLink";
import { FormattedBitcoinAmount } from "src/components/FormattedBitcoinAmount";
import FormattedFiatAmount from "src/components/FormattedFiatAmount";
import Loading from "src/components/Loading";
import LottieLoading from "src/components/LottieLoading";
import QRCode from "src/components/QRCode";
import { Alert, AlertDescription, AlertTitle } from "src/components/ui/alert";
import { Button } from "src/components/ui/button";
import {
  Card,
  CardContent,
  CardDescription,
  CardHeader,
  CardTitle,
} from "src/components/ui/card";
import { ExternalLinkButton } from "src/components/ui/custom/external-link-button";
import {
  Tooltip,
  TooltipContent,
  TooltipProvider,
  TooltipTrigger,
} from "src/components/ui/tooltip";
import { useBalances } from "src/hooks/useBalances";
import { useChannels } from "src/hooks/useChannels";
import { useInfo } from "src/hooks/useInfo";
import { useMempoolApi } from "src/hooks/useMempoolApi";
import { useSwap } from "src/hooks/useSwaps";
import { useSyncWallet } from "src/hooks/useSyncWallet";
import { copyToClipboard } from "src/lib/clipboard";
import { SwapIn } from "src/types";

const LIGHTNING_PAYMENT_DELAYED_MS = 5 * 60 * 1000;

export default function SwapInStatus() {
  const { data: info } = useInfo();
  useSyncWallet(); // ensure funds show up on node page after swap completes
  const { swapId } = useParams() as { swapId: string };
  const { data: swap } = useSwap<SwapIn>(swapId, true);
  const { data: balances } = useBalances(true);
  const { data: channels } = useChannels(true);
  const { data: lockupTxStatus } = useMempoolApi<{
    confirmed: boolean;
    block_time?: number;
  }>(
    swap?.state === "PENDING" && swap.lockupTxId
      ? `/tx/${swap.lockupTxId}/status`
      : undefined,
    60_000
  );
  const lockupConfirmedAt = lockupTxStatus?.confirmed
    ? lockupTxStatus.block_time
    : undefined;
  const [isLightningPaymentDelayed, setLightningPaymentDelayed] =
    React.useState(false);
  React.useEffect(() => {
    if (!lockupConfirmedAt) {
      return;
    }
    const timeout = setTimeout(
      () => setLightningPaymentDelayed(true),
      Math.max(
        lockupConfirmedAt * 1000 + LIGHTNING_PAYMENT_DELAYED_MS - Date.now(),
        0
      )
    );
    return () => clearTimeout(timeout);
  }, [lockupConfirmedAt]);

  const [searchParams] = useSearchParams();

  const isInternalSwap = searchParams.has("internal", "true");

  if (!swap) {
    return <Loading />;
  }

  const copyPaymentHash = () => {
    copyToClipboard(swap.paymentHash);
  };

  const copyAddress = () => {
    copyToClipboard(swap.lockupAddress);
  };

  const copyAmount = () => {
    copyToClipboard(swap.sendAmountSat.toString());
  };

  const swapStatus = swap.state;
  const isWaitingForLightningPayment =
    swapStatus === "PENDING" && !!lockupTxStatus?.confirmed;
  const receiveAmountSat = new Invoice({ pr: swap.invoice }).satoshi;
  const hasLowReceivingCapacity =
    !!balances && balances.lightning.totalReceivableSat < receiveAmountSat;
  const offlineChannelsCount =
    channels?.filter((channel) => channel.status === "offline").length ?? 0;
  const statusText = {
    SUCCESS: "Swap Successful",
    FAILED: "Swap Failed",
    REFUNDED: "Swap Refunded",
    PENDING: swap.lockupTxId
      ? isWaitingForLightningPayment
        ? "Waiting for lightning payment"
        : "Waiting for confirmation"
      : isInternalSwap
        ? "Depositing on-chain funds"
        : "Waiting for deposit",
  };

  return (
    <div className="grid gap-5">
      <AppHeader pageTitle="Swap In" title="Swap In" />
      <div className="w-full max-w-lg">
        <Card className="w-full md:max-w-xs">
          <CardHeader>
            <CardTitle className="flex justify-center">
              {swapStatus === "PENDING" && <Loading className="w-4 h-4 mr-2" />}
              {statusText[swapStatus]}
            </CardTitle>
            <CardDescription className="flex items-center justify-center gap-2 text-muted-foreground text-sm">
              Swap ID: {swap.id}{" "}
              <CopyIcon
                className="cursor-pointer text-muted-foreground size-4"
                onClick={() => {
                  copyToClipboard(swap.id);
                }}
              />
            </CardDescription>
          </CardHeader>
          <CardContent className="flex flex-col items-center gap-4">
            {swapStatus === "SUCCESS" ? (
              <>
                <CircleCheckIcon className="w-60 h-60" />
                <div className="flex flex-col gap-2 items-center">
                  <p className="text-xl font-bold slashed-zero text-center">
                    <FormattedBitcoinAmount
                      amountMsat={(swap.receiveAmountSat as number) * 1000}
                    />
                  </p>
                  <FormattedFiatAmount
                    amountSat={swap.receiveAmountSat as number}
                  />
                </div>
                <Button onClick={copyPaymentHash} variant="outline">
                  <CopyIcon />
                  Copy Payment Hash
                </Button>
              </>
            ) : (
              <>
                {(swapStatus === "REFUNDED" || swapStatus === "FAILED") && (
                  <CircleXIcon className="w-60 h-60" />
                )}
                {swapStatus === "PENDING" &&
                  (swap.lockupTxId || isInternalSwap ? (
                    <LottieLoading />
                  ) : (
                    <QRCode
                      value={`bitcoin:${swap.lockupAddress}?amount=${swap.sendAmountSat / 100_000_000}`}
                    />
                  ))}
                <div className="flex flex-col gap-2 items-center">
                  <div className="flex items-center gap-2">
                    <p className="text-xl font-bold slashed-zero text-center">
                      <FormattedBitcoinAmount
                        amountMsat={swap.sendAmountSat * 1000}
                      />
                    </p>
                    {!swap.lockupTxId && !isInternalSwap && (
                      <CopyIcon
                        className="cursor-pointer text-muted-foreground size-4 shrink-0"
                        onClick={copyAmount}
                      />
                    )}
                  </div>
                  <FormattedFiatAmount amountSat={swap.sendAmountSat} />
                </div>
                {!swap.lockupTxId && !isInternalSwap && (
                  <div className="flex w-full flex-col gap-3">
                    {swap.state !== "FAILED" && (
                      <Button
                        className="w-full"
                        onClick={copyAddress}
                        variant="outline"
                      >
                        <CopyIcon />
                        Copy Address
                      </Button>
                    )}
                    {swap.state === "PENDING" && (
                      <ExternalLinkButton
                        to={`bitcoin:${swap.lockupAddress}?amount=${swap.sendAmountSat / 100_000_000}`}
                        variant="secondary"
                        className="w-full"
                      >
                        Open in External Wallet
                        <ExternalLinkIcon />
                      </ExternalLinkButton>
                    )}
                  </div>
                )}
              </>
            )}
            {isWaitingForLightningPayment && hasLowReceivingCapacity && (
              <Alert variant="warning">
                <AlertTriangleIcon className="h-4 w-4" />
                <AlertTitle>Not enough receiving capacity</AlertTitle>
                <AlertDescription className="inline">
                  This swap needs{" "}
                  <FormattedBitcoinAmount
                    amountMsat={receiveAmountSat * 1000}
                  />{" "}
                  of receiving capacity.{" "}
                  <Link className="underline" to="/channels/incoming">
                    Increase your receiving capacity
                  </Link>{" "}
                  before the swap expires.
                </AlertDescription>
              </Alert>
            )}
            {isWaitingForLightningPayment &&
              !hasLowReceivingCapacity &&
              offlineChannelsCount > 0 && (
                <Alert variant="warning">
                  <AlertTriangleIcon className="h-4 w-4" />
                  <AlertTitle>
                    {offlineChannelsCount === channels?.length
                      ? "Your channels are offline"
                      : "Some of your channels are offline"}
                  </AlertTitle>
                  <AlertDescription className="inline">
                    The lightning payment may not arrive until{" "}
                    <Link className="underline" to="/channels">
                      your channels
                    </Link>{" "}
                    are back online.
                  </AlertDescription>
                </Alert>
              )}
            {/* We only show status screen once bitcoin is locked up */}
            {swap.lockupTxId ? (
              <div className="flex flex-col justify-start gap-2 w-full mt-2">
                {swapStatus === "SUCCESS" && (
                  <>
                    <div className="flex items-center text-muted-foreground text-sm">
                      <CircleCheckIcon className="w-5 h-5 mr-2 text-green-600 dark:text-emerald-500" />
                      Funds received via lightning
                    </div>
                    <Divider color="border-green-600 dark:border-emerald-500" />
                    <div className="flex items-center text-muted-foreground text-sm">
                      <CircleCheckIcon className="w-5 h-5 mr-2 text-green-600 dark:text-emerald-500" />
                      <div className="flex items-center gap-2">
                        <p>On-chain deposit confirmed</p>
                        <ExternalLink
                          to={`${info?.mempoolUrl}/tx/${swap.lockupTxId}`}
                          className="flex items-center underline text-foreground"
                        >
                          View
                        </ExternalLink>
                      </div>
                    </div>
                    <Divider color="border-green-600 dark:border-emerald-500" />
                  </>
                )}
                {isWaitingForLightningPayment && (
                  <>
                    <div className="flex items-center text-muted-foreground text-sm">
                      <Loading className="w-5 h-5 mr-2" />
                      {isLightningPaymentDelayed ? (
                        <TooltipProvider>
                          <Tooltip>
                            <TooltipTrigger>
                              <div className="flex items-center gap-2">
                                <p>Waiting for lightning payment...</p>
                                <CircleHelpIcon className="h-4 w-4 text-muted-foreground" />
                              </div>
                            </TooltipTrigger>
                            <TooltipContent className="max-w-xs">
                              This is taking longer than normal. Contact the
                              swap provider with your swap ID. If the swap
                              expires, your deposit is refunded.
                            </TooltipContent>
                          </Tooltip>
                        </TooltipProvider>
                      ) : (
                        <p>Waiting for lightning payment...</p>
                      )}
                    </div>
                    <Divider color="border-green-600 dark:border-emerald-500" />
                    <div className="flex items-center text-muted-foreground text-sm">
                      <CircleCheckIcon className="w-5 h-5 mr-2 text-green-600 dark:text-emerald-500" />
                      <div className="flex items-center gap-2">
                        <p>On-chain deposit confirmed</p>
                        <ExternalLink
                          to={`${info?.mempoolUrl}/tx/${swap.lockupTxId}`}
                          className="flex items-center underline text-foreground"
                        >
                          View
                        </ExternalLink>
                      </div>
                    </div>
                    <Divider color="border-green-600 dark:border-emerald-500" />
                  </>
                )}
                {swapStatus === "PENDING" && !isWaitingForLightningPayment && (
                  <>
                    <div className="flex items-center text-muted-foreground text-sm">
                      <Loading className="w-5 h-5 mr-2" />
                      <div className="flex items-center gap-2">
                        <p>Waiting for 1 on-chain confirmation...</p>
                        <ExternalLink
                          to={`${info?.mempoolUrl}/tx/${swap.lockupTxId}`}
                          className="flex items-center underline text-foreground"
                        >
                          View
                        </ExternalLink>
                      </div>
                    </div>
                    <Divider color="border-green-600 dark:border-emerald-500" />
                  </>
                )}
                {swapStatus === "REFUNDED" && (
                  <>
                    <div className="flex items-center text-muted-foreground text-sm">
                      <CircleCheckIcon className="w-5 h-5 mr-2 text-green-600 dark:text-emerald-500" />
                      <div className="flex items-center gap-2">
                        <p>Refund initiated</p>
                        <ExternalLink
                          to={`${info?.mempoolUrl}/tx/${swap.claimTxId}`}
                          className="flex items-center underline text-foreground"
                        >
                          View
                        </ExternalLink>
                      </div>
                    </div>
                    <Divider color="border-green-600 dark:border-emerald-500" />
                  </>
                )}
                {(swapStatus === "FAILED" || swapStatus === "REFUNDED") && (
                  <>
                    <div className="flex items-center text-muted-foreground text-sm">
                      <CircleAlertIcon className="w-5 h-5 mr-2 text-red-500" />
                      <TooltipProvider>
                        <Tooltip>
                          <TooltipTrigger>
                            <div className="flex items-center gap-2">
                              <p>On-chain deposit failed</p>
                              <ExternalLink
                                to={`${info?.mempoolUrl}/tx/${swap.lockupTxId}`}
                                className="flex items-center underline text-foreground"
                              >
                                View
                              </ExternalLink>
                              <CircleHelpIcon className="h-4 w-4 text-muted-foreground" />
                            </div>
                          </TooltipTrigger>
                          <TooltipContent>
                            Deposit usually fails when there is an amount
                            mismatch or if Boltz failed to send the lightning
                            payment to your node.
                            {swapStatus !== "REFUNDED" &&
                              " You can use the Swap Refund button in Settings -> Debug Tools to claim the locked up bitcoin."}
                          </TooltipContent>
                        </Tooltip>
                      </TooltipProvider>
                    </div>
                    <Divider color="border-red-500" />
                  </>
                )}
                <div className="flex items-center text-muted-foreground text-sm">
                  <CircleCheckIcon className="w-5 h-5 mr-2 text-green-600 dark:text-emerald-500" />
                  Swap initiated
                </div>
              </div>
            ) : swapStatus === "FAILED" ? (
              <>
                <div className="flex items-center text-muted-foreground text-sm">
                  <CircleAlertIcon className="w-5 h-5 mr-2 text-red-500" />
                  <TooltipProvider>
                    <Tooltip>
                      <TooltipTrigger>
                        <div className="flex items-center gap-2">
                          <p>On-chain deposit failed</p>
                          <ExternalLink
                            to={`${info?.mempoolUrl}/address/${swap.lockupAddress}`}
                            className="flex items-center underline text-foreground"
                          >
                            View
                          </ExternalLink>
                          <CircleHelpIcon className="h-4 w-4 text-muted-foreground" />
                        </div>
                      </TooltipTrigger>
                      <TooltipContent>
                        Deposit usually fails when there is an amount mismatch
                        or if Boltz failed to send the lightning payment to your
                        node. You can use the Swap Refund button in Settings{" "}
                        {"->"} Debug Tools to claim the locked up bitcoin.
                      </TooltipContent>
                    </Tooltip>
                  </TooltipProvider>
                </div>
              </>
            ) : null}
          </CardContent>
        </Card>
      </div>
    </div>
  );
}

const Divider = ({ color }: { color: string }) => (
  <div className={`ml-2.25 py-1 border-l ${color}`}></div>
);
