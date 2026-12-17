import React from "react";
import { useLocation, useNavigate } from "react-router";
import { toast } from "sonner";
import { ReceiptTextIcon } from "lucide-react";
import type { Invoice } from "@getalby/lightning-tools/bolt11";
import AppHeader from "src/components/AppHeader";
import { CurrencyInputField } from "src/components/CurrencyInputField";
import Loading from "src/components/Loading";
import { LinkButton } from "src/components/ui/custom/link-button";
import { LoadingButton } from "src/components/ui/custom/loading-button";
import { useBalances } from "src/hooks/useBalances";
import { PayInvoiceRequest, PayInvoiceResponse } from "src/types";
import { request } from "src/utils/request";

export default function PayOffer() {
  const { state } = useLocation();
  const navigate = useNavigate();
  const { data: balances } = useBalances();

  const offer = state?.args?.offer as string | undefined;
  const [amountSat, setAmountSat] = React.useState("");
  const [isLoading, setLoading] = React.useState(false);
  const [errorMessage, setErrorMessage] = React.useState("");

  React.useEffect(() => {
    if (!offer) {
      navigate("/wallet/send");
    }
  }, [navigate, offer]);

  const onSubmit = async (event: React.FormEvent<HTMLFormElement>) => {
    event.preventDefault();
    if (!offer) {
      return;
    }
    setErrorMessage("");
    try {
      setLoading(true);
      const payload: PayInvoiceRequest = {};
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
      if (!response?.preimage) {
        throw new Error("No preimage in response");
      }
      const paidAmountSat = Math.max(
        1,
        Math.round((response.amountMsat || Number(amountSat || 0) * 1000) / 1000)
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
      <div className="w-full md:max-w-lg">
        <form onSubmit={onSubmit} className="grid gap-6">
          <div className="grid gap-2">
            <div className="flex items-start gap-2 rounded-md border p-3">
              <ReceiptTextIcon className="size-4 mt-0.5 shrink-0 text-muted-foreground" />
              <p className="text-xs break-all line-clamp-3">{offer}</p>
            </div>
          </div>
          <CurrencyInputField
            id="amount"
            valueSat={amountSat}
            onValueSatChange={setAmountSat}
            minSat={1}
            maxSat={balances.lightning.totalSpendableSat}
            description="Leave empty if the offer already specifies the amount."
            contextRows={[
              {
                label: "Lightning balance",
                amountSat: balances.lightning.totalSpendableSat,
              },
            ]}
          />
          {errorMessage && (
            <p className="text-sm text-destructive break-anywhere">{errorMessage}</p>
          )}
          <div className="flex gap-2">
            <LinkButton to="/wallet/send" variant="outline">
              Back
            </LinkButton>
            <LoadingButton loading={isLoading} type="submit" className="flex-1">
              Pay Offer
            </LoadingButton>
          </div>
        </form>
      </div>
    </div>
  );
}
