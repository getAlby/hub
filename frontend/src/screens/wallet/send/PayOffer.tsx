import React from "react";
import { useLocation, useNavigate } from "react-router";
import { ArrowLeftIcon, InfoIcon } from "lucide-react";
import { toast } from "sonner";
import type { Invoice } from "@getalby/lightning-tools/bolt11";
import AppHeader from "src/components/AppHeader";
import { CurrencyInputField } from "src/components/CurrencyInputField";
import { FormattedBitcoinAmount } from "src/components/FormattedBitcoinAmount";
import { InsufficientLightningBalanceAlert } from "src/components/InsufficientLightningBalanceAlert";
import Loading from "src/components/Loading";
import { PaymentFailedAlert } from "src/components/PaymentFailedAlert";
import { PendingPaymentAlert } from "src/components/PendingPaymentAlert";
import { Alert, AlertDescription, AlertTitle } from "src/components/ui/alert";
import {
  Card,
  CardContent,
  CardFooter,
  CardHeader,
  CardTitle,
} from "src/components/ui/card";
import { LinkButton } from "src/components/ui/custom/link-button";
import { LoadingButton } from "src/components/ui/custom/loading-button";
import { useBalances } from "src/hooks/useBalances";
import PayFromSelect from "src/screens/wallet/send/PayFromSelect";
import { PayInvoiceRequest, PayInvoiceResponse } from "src/types";
import { request } from "src/utils/request";

export default function PayOffer() {
  const { state } = useLocation();
  const navigate = useNavigate();
  const { data: balances } = useBalances();

  const offer = state?.args?.offer as string | undefined;
  const [amountSat, setAmountSat] = React.useState("");
  const [appId, setAppId] = React.useState<number>();
  const [isLoading, setLoading] = React.useState(false);
  const [errorMessage, setErrorMessage] = React.useState("");
  const [pendingMessage, setPendingMessage] = React.useState("");

  React.useEffect(() => {
    if (!offer) {
      navigate("/wallet/send");
    }
  }, [navigate, offer]);

  const confirmPayment = async () => {
    if (!offer) {
      return;
    }
    setErrorMessage("");
    setPendingMessage("");
    try {
      setLoading(true);
      const payload: PayInvoiceRequest = {
        fromAppId: appId,
      };
      if (amountSat) {
        payload.amountSat = Number(amountSat);
      }
      const response = await request<PayInvoiceResponse>(
        `/api/payments/${encodeURIComponent(offer)}`,
        {
          method: "POST",
          headers: {
            "Content-Type": "application/json",
          },
          body: JSON.stringify(payload),
        }
      );
      const pendingResponse = response as
        (PayInvoiceResponse & { state?: string; message?: string }) | undefined;
      if (pendingResponse?.state === "pending") {
        // the payment was sent but its result is not known yet: it is
        // pending, not failed. A retry is refused while it stays pending.
        setPendingMessage(
          pendingResponse.message ||
            "The payment is still pending. Check the transaction list before trying again."
        );
        toast("BOLT-12 offer payment is pending");
        return;
      }
      if (!response?.preimage) {
        throw new Error("No preimage in response");
      }
      const paidAmountSat = Math.max(
        1,
        Math.round(
          (response.amountMsat || Number(amountSat || 0) * 1000) / 1000
        )
      );
      navigate("/wallet/send/success", {
        state: {
          preimage: response.preimage,
          pageTitle: "Pay BOLT-12 Offer",
          to: "BOLT-12 Offer",
          invoice: { satoshi: paidAmountSat } as Invoice,
          amountSat: paidAmountSat,
        },
        replace: true,
      });
      toast("Successfully paid BOLT-12 offer");
    } catch (error) {
      setErrorMessage("" + error);
      toast.error("Failed to pay BOLT-12 offer", {
        description: "" + error,
      });
    } finally {
      setLoading(false);
    }
  };

  if (!offer || !balances) {
    return <Loading />;
  }

  return (
    <div className="grid gap-4">
      <AppHeader pageTitle="Pay BOLT-12 Offer" title="Pay BOLT-12 Offer" />
      <div className="max-w-lg grid gap-4">
        <PendingPaymentAlert />
        {pendingMessage && (
          <Alert>
            <InfoIcon className="h-4 w-4" />
            <AlertTitle>Payment Pending</AlertTitle>
            <AlertDescription>{pendingMessage}</AlertDescription>
          </Alert>
        )}
        {errorMessage && (
          <PaymentFailedAlert errorMessage={errorMessage} invoice={offer} />
        )}
      </div>
      <div className="w-full md:max-w-lg">
        <Card>
          <CardHeader>
            <CardTitle className="text-center">Confirm Payment</CardTitle>
          </CardHeader>
          <CardContent className="grid gap-6 pt-2">
            <CurrencyInputField
              id="amount"
              label="Amount"
              valueSat={amountSat}
              onValueSatChange={setAmountSat}
              minSat={1}
              maxSat={balances.lightning.totalSpendableSat}
              description="Leave empty if the offer already fixes the amount."
              autoFocus
            />
          </CardContent>
          <CardFooter className="flex flex-col gap-2 pt-2">
            <PayFromSelect appId={appId} onChange={setAppId} />
            <InsufficientLightningBalanceAlert
              className="mb-2"
              amountSat={+amountSat || 0}
            />
            <LoadingButton
              onClick={confirmPayment}
              loading={isLoading}
              className="w-full"
            >
              Confirm Payment
            </LoadingButton>
            <div className="flex items-center justify-between gap-2 text-muted-foreground text-xs sensitive slashed-zero">
              Lightning Balance:{" "}
              <FormattedBitcoinAmount
                amountMsat={balances.lightning.totalSpendableMsat}
              />
            </div>
            <LinkButton to="/wallet/send" variant="link" className="w-full">
              <ArrowLeftIcon className="w-4 h-4 mr-2" />
              Back
            </LinkButton>
          </CardFooter>
        </Card>
      </div>
    </div>
  );
}
