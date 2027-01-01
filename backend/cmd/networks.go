package cmd

import (
	"context"
	"errors"
	"os"
	"path/filepath"

	"github.com/smisla-net/huetix/backend/gateway"
)

const (
	configuredNetworksFlag     = "networks"
	configuredNetworkDirectory = "/run/huetix-networks"
	configuredNetworkUID       = 10001
)

var errConfiguredNetworks = errors.New("first-owner Network profile refused")

type configuredNetworkSources struct{ bscKey string }

// The only network configuration file is the private encryption key.
// Credentials for all four configurable networks come from the owner UI.
func loadConfiguredNetworkSources(dir string, uid uint32, report func(string)) configuredNetworkSources {
	physical, err := filepath.EvalSymlinks(dir)
	if errors.Is(err, os.ErrNotExist) {
		return configuredNetworkSources{}
	}
	if err != nil || physical != dir {
		report("optional network source directory refused")
		return configuredNetworkSources{}
	}
	protected := func(name string, limit int64) string {
		path := filepath.Join(dir, name)
		info, err := os.Lstat(path)
		if errors.Is(err, os.ErrNotExist) {
			return ""
		}
		if err != nil || info.Mode() != 0400 || info.Size() < 1 || info.Size() > limit || !configuredNetworkOwner(info, uid) {
			report("optional network source refused: " + name)
			return ""
		}
		return path
	}
	return configuredNetworkSources{bscKey: protected("bsc-key", 32)}
}
func (s configuredNetworkSources) configure(ctx context.Context, workers *gateway.Workers,
	eth gatewayEthereumSchema, allowOffers bool,
) error {
	key, err := os.ReadFile(s.bscKey)
	if err != nil || workers.ConfigureWorkspaceBSC(ctx, gateway.RPCConfig{}, key) != nil {
		return errConfiguredNetworks
	}
	return workers.ConfigureWorkspaceSources(ctx, key, gateway.EthereumRuntimeConfig{
		Schema: eth.tokens, USDC: eth.usdc, Native: eth.native, DelegatedSchema: eth.delegated,
		USDTIssuance: true, USDCIssuance: true, NativeIssuance: true}, gateway.TRONRuntimeConfig{
		Schema: eth.tron, USDTIssuance: true, TRXIssuance: true}, allowOffers)
}
