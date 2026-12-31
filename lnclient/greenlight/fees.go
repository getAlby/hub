package greenlight

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"strings"
	"time"

	"github.com/getAlby/hub/lnclient/cln/clngrpc"
	"github.com/getAlby/hub/logger"
)

// onchainFeerate returns the mempool estimate that Alby Hub's withdrawal UI
// also uses by default. Greenlight/CLN's own estimate can be far higher,
// especially on testnet3.
func (g *GreenlightService) onchainFeerate(ctx context.Context) (*clngrpc.Feerate, error) {
	if g.config.MempoolApi == "" {
		return nil, nil
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	url := strings.TrimRight(g.config.MempoolApi, "/") + "/v1/fees/recommended"
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, fmt.Errorf("could not get on-chain fee estimate: %w", err)
	}
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("could not get on-chain fee estimate: %w", err)
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("could not get on-chain fee estimate: mempool returned %s", res.Status)
	}
	var fees struct {
		FastestFee float64 `json:"fastestFee"`
	}
	if err := json.NewDecoder(res.Body).Decode(&fees); err != nil {
		return nil, fmt.Errorf("could not read on-chain fee estimate: %w", err)
	}
	rate := math.Ceil(fees.FastestFee)
	if rate < 1 || rate > math.MaxUint32/1000 {
		return nil, fmt.Errorf("invalid on-chain fee estimate: %v sat/vB", fees.FastestFee)
	}
	return &clngrpc.Feerate{Style: &clngrpc.Feerate_Perkb{Perkb: uint32(rate) * 1000}}, nil
}

// defaultOnchainFeerate falls back to the node's own fee estimate (nil) when
// mempool is unavailable.
func (g *GreenlightService) defaultOnchainFeerate(ctx context.Context) *clngrpc.Feerate {
	fee, err := g.onchainFeerate(ctx)
	if err != nil {
		logger.Logger.WithError(err).Warn("Greenlight: using the node's default on-chain fee rate")
		return nil
	}
	return fee
}
