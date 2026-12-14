import React from "react";
import { useLocation, useNavigate } from "react-router";
import { toast } from "sonner";
import {
  ArrowLeftIcon,
  CheckCircle2Icon,
  CopyIcon,
  ReceiptTextIcon,
} from "lucide-react";
import AppHeader from "src/components/AppHeader";
import { FormattedBitcoinAmount } from "src/components/FormattedBitcoinAmount";
import Loading from "src/components/Loading";
import { Button } from "src/components/ui/button";
import {
  Card,
  CardContent,
  CardFooter,
  CardHeader,
  CardTitle,
} from "src/components/ui/card";
import { CurrencyInputField } from "src/components/CurrencyInputField";
import { LinkButton } from "src/components/ui/custom/link-button";
import { LoadingButton } from "src/components/ui/custom/loading-button";
import { Input } from "src/components/ui/input";
import { Label } from "src/components/ui/label";
import { useBalances } from "src/hooks/useBalances";
import { copyToClipboard } from "src/lib/clipboard";
import { PayOfferRequest, PayOfferResponse } from "src/types";
import { request } from "src/utils/request";

export default function PayOffer() {
  const { state } = useLocation();
  const navigate = useNavigate();
  const { data: balances } = useBalances();

  const offer = state?.args?.offer as string | undefined;
  const [amountSat, setAmountSat] = React.useState("");
  const [payerNote, setPayerNote] = React.useState("");
  const [isLoading, setLoading] = React.useState(false);
  const [errorMessage, setErrorMessage] = React.useState("");
  const [result, setResult] = React.useState<PayOfferResponse | null>(null);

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
      const payload: PayOfferRequest = {
        offer,
        payerNote: payerNote.trim() || undefined,
      };
      if (amountSat) {
        payload.amountSat = Number(amountSat);
      }
      const response = await request<PayOfferResponse>("/api/offers/pay", {
        method: "POST",
        headers: {
          "Content-Type": "application/json",
        },
        body: JSON.stringify(payload),
      });
      if (!response?.preimage) {
        throw new Error("No preimage in response");
      }
      setResult(response);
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

  if (result) {
    return (
      <div className="grid gap-4">
        <AppHeader pageTitle="Pay BOLT-12 Offer" title="Pay BOLT-12 Offer" />
        <div className="w-full md:max-w-lg">
          <Card>
            <CardHeader>
              <CardTitle className="flex items-center justify-center gap-2 text-center">
                <CheckCircle2Icon className="size-5 text-green-500" />
                Payment Successful
              </CardTitle>
            </CardHeader>
            <CardContent className="flex flex-col items-center gap-4">
              <p className="text-sm text-muted-foreground text-center">
                {result.feeMsat > 0 ? (
                  <>
                    Fee paid:{" "}
                    <FormattedBitcoinAmount amountMsat={result.feeMsat} />
                  </>
                ) : (
                  "No routing fee reported."
                )}
              </p>
              <p className="text-xs text-muted-foreground text-center">
                This BOLT-12 payment is not yet shown in the transaction
                history.
              </p>
            </CardContent>
            <CardFooter className="flex flex-col gap-3">
              <Button
                className="w-full"
                variant="outline"
                onClick={() => copyToClipboard(result.preimage)}
              >
                <CopyIcon className="size-4" />
                Copy Preimage
              </Button>
              <LinkButton to="/wallet/send" variant="outline" className="w-full">
                <ArrowLeftIcon className="size-4" />
                Back to Send
              </LinkButton>
            </CardFooter>
          </Card>
        </div>
      </div>
    );
  }

  return (
    <div className="grid gap-4">
      <AppHeader pageTitle="Pay BOLT-12 Offer" title="Pay BOLT-12 Offer" />
      <div className="w-full md:max-w-lg">
        <form onSubmit={onSubmit} className="grid gap-6">
          <div className="grid gap-2">
            <Label>Offer</Label>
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
          <div className="grid gap-2">
            <Label htmlFor="payer-note">Payer note (optional)</Label>
            <Input
              id="payer-note"
              value={payerNote}
              onChange={(event) => setPayerNote(event.target.value)}
              placeholder="Note to the recipient"
            />
          </div>
          {errorMessage && (
            <p className="text-sm text-destructive break-anywhere">
              {errorMessage}
            </p>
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
