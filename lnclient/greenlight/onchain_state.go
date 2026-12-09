package greenlight

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"sync"

	"github.com/getAlby/hub/lnclient/cln/clngrpc"
	"github.com/getAlby/hub/logger"
)

// Small persisted on-chain view state (workDir/onchain_state.json):
//   - first-seen times of wallet transactions: listtransactions has no
//     timestamp, so CreatedAt used to be re-estimated as now - depth*600 on
//     every call and drifted between calls (live testnet B5);
//   - the last address handed out as "unused": LDK returns the same
//     address until it receives funds, Greenlight used to mint a new one on
//     every call (live testnet B6), growing the wallet's lookahead.

const onchainStateFile = "onchain_state.json"

type onchainState struct {
	TxFirstSeen   map[string]uint64 `json:"tx_first_seen"`
	UnusedAddress string            `json:"unused_address,omitempty"`
}

type onchainStateStore struct {
	mu     sync.Mutex
	loaded bool
	st     onchainState
}

func (g *GreenlightService) onchainStateLocked() *onchainState {
	s := &g.onchain
	if !s.loaded {
		s.loaded = true
		s.st = onchainState{TxFirstSeen: map[string]uint64{}}
		if g.workDir != "" {
			if data, err := os.ReadFile(filepath.Join(g.workDir, onchainStateFile)); err == nil { // #nosec G304 -- hub workdir
				var st onchainState
				if json.Unmarshal(data, &st) == nil {
					if st.TxFirstSeen == nil {
						st.TxFirstSeen = map[string]uint64{}
					}
					s.st = st
				}
			}
		}
	}
	return &s.st
}

func (g *GreenlightService) saveOnchainStateLocked() {
	if g.workDir == "" {
		return
	}
	data, err := json.Marshal(g.onchain.st)
	if err != nil {
		return
	}
	p := filepath.Join(g.workDir, onchainStateFile)
	tmp := p + ".tmp"
	if err := os.WriteFile(tmp, data, 0o600); err != nil {
		logger.Logger.WithError(err).Warn("greenlight: failed to persist on-chain state")
		return
	}
	if err := os.Rename(tmp, p); err != nil {
		logger.Logger.WithError(err).Warn("greenlight: failed to persist on-chain state")
	}
}

// stableTxTimes assigns each txid a time once and returns it afterwards.
func (g *GreenlightService) stableTxTimes(estimates map[string]uint64) map[string]uint64 {
	g.onchain.mu.Lock()
	defer g.onchain.mu.Unlock()
	st := g.onchainStateLocked()
	changed := false
	out := make(map[string]uint64, len(estimates))
	for txid, est := range estimates {
		seen, ok := st.TxFirstSeen[txid]
		if !ok {
			// set once, never moved: the first sighting (or, for a tx
			// first found already confirmed, its depth estimate)
			st.TxFirstSeen[txid] = est
			seen = est
			changed = true
		}
		out[txid] = seen
	}
	if changed {
		g.saveOnchainStateLocked()
	}
	return out
}

func (g *GreenlightService) GetUnusedOnchainAddress(ctx context.Context) (string, error) {
	g.onchain.mu.Lock()
	st := g.onchainStateLocked()
	cached := st.UnusedAddress
	g.onchain.mu.Unlock()

	if cached != "" {
		spent := true
		funds, err := g.client.ListFunds(ctx, &clngrpc.ListfundsRequest{Spent: &spent})
		if err == nil {
			used := false
			for _, o := range funds.Outputs {
				if o != nil && o.Address != nil && *o.Address == cached {
					used = true
					break
				}
			}
			if !used {
				return cached, nil
			}
		}
		// on error fall through to a fresh address: never hand out an
		// address we could not prove unused
	}

	addr, err := g.GetNewOnchainAddress(ctx)
	if err != nil {
		return "", err
	}
	g.onchain.mu.Lock()
	g.onchainStateLocked().UnusedAddress = addr
	g.saveOnchainStateLocked()
	g.onchain.mu.Unlock()
	return addr, nil
}
