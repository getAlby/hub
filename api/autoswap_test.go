package api

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/getAlby/hub/swaps"
	"github.com/getAlby/hub/tests/mocks"
)

type autoSwapConfigSwapsService struct {
	swaps.SwapsService
	decryptedXpub string
}

func (svc *autoSwapConfigSwapsService) GetDecryptedAutoSwapXpub() string {
	return svc.decryptedXpub
}

func TestGetAutoSwapConfig(t *testing.T) {
	testCases := []struct {
		name                    string
		storedDestination       string
		decryptedXpub           string
		expectedDestination     string
		expectedDestinationType string
	}{
		{
			name: "on-chain balance",
		},
		{
			name:                    "single address",
			storedDestination:       "bcrt1q6rz28mcfaxtmd6v789l9rrlrusdprr9pz3cppk",
			expectedDestination:     "bcrt1q6rz28mcfaxtmd6v789l9rrlrusdprr9pz3cppk",
			expectedDestinationType: "address",
		},
		{
			name:                    "xpub",
			storedDestination:       "encrypted",
			decryptedXpub:           "tpubtest",
			expectedDestination:     "tpubtest",
			expectedDestinationType: "xpub",
		},
	}

	for _, testCase := range testCases {
		t.Run(testCase.name, func(t *testing.T) {
			cfg := mocks.NewMockConfig(t)
			svc := mocks.NewMockService(t)
			svc.On("GetSwapsService").Return(&autoSwapConfigSwapsService{decryptedXpub: testCase.decryptedXpub})
			cfg.On("Get", "AutoSwapBalanceThreshold", "").Return("200000", nil)
			cfg.On("Get", "AutoSwapAmount", "").Return("100000", nil)
			cfg.On("Get", "AutoSwapDestination", "").Return(testCase.storedDestination, nil)

			theAPI := &api{cfg: cfg, svc: svc}
			autoSwapConfig, err := theAPI.GetAutoSwapConfig()

			require.NoError(t, err)
			require.True(t, autoSwapConfig.Enabled)
			require.Equal(t, uint64(200000), autoSwapConfig.BalanceThresholdSat)
			require.Equal(t, uint64(100000), autoSwapConfig.SwapAmountSat)
			require.Equal(t, testCase.expectedDestination, autoSwapConfig.Destination)
			require.Equal(t, testCase.expectedDestinationType, autoSwapConfig.DestinationType)
		})
	}
}
