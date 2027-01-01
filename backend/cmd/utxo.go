package cmd

import (
	"context"
	"database/sql"
	"log"
	"os"
	"sync"

	"github.com/smisla-net/huetix/backend/gateway"
	"github.com/smisla-net/huetix/backend/gateway/btcsource"
	"github.com/smisla-net/huetix/backend/gateway/delivery"
	"github.com/smisla-net/huetix/backend/gateway/ltcsource"
	"github.com/smisla-net/huetix/backend/gateway/utxo"
)

// Source selection, installation and permission to issue are independent.
// Stock startup never selects a laboratory chain or a wallet RPC.
func configureBitcoin(ctx context.Context, db *sql.DB) (*utxo.Rail, error) {
	var source utxo.Source
	switch os.Getenv("HUETIX_M0_BITCOIN_SOURCE") {
	case "":
	case "public-pair":
		source = btcsource.NewPublicBitcoin()
	case "core":
		c, err := btcsource.NewBitcoin(btcsource.ClientConfig{Endpoint: os.Getenv("HUETIX_M0_BITCOIN_RPC"), Username: os.Getenv("HUETIX_M0_BITCOIN_RPC_USER"), Password: os.Getenv("HUETIX_M0_BITCOIN_RPC_PASSWORD")})
		if err == nil {
			source = c
		} else {
			log.Print("Bitcoin Core source refused")
		}
	default:
		log.Print("Bitcoin source unavailable")
	}
	return utxo.OpenMain(ctx, db, "bitcoin:main", source, os.Getenv("HUETIX_M0_BITCOIN_ISSUANCE") == "1", os.Getenv("HUETIX_M0_BITCOIN_RESERVATIONS"))
}

// Every enrolled chain must be opened so its stale progress is cleared
// before the shared delivery worker starts. A source outage stays local.
func configuredRails(ctx context.Context, db *sql.DB) (bitcoin, litecoin *utxo.Rail, err error) {
	rows, e := db.QueryContext(ctx, "SELECT network FROM huetix_utxo.chains ORDER BY network")
	if e != nil {
		return nil, nil, utxo.ErrStorage
	}
	defer rows.Close()
	var btc, ltc bool
	for rows.Next() {
		var network string
		if rows.Scan(&network) != nil {
			return nil, nil, utxo.ErrStorage
		}
		switch network {
		case "bitcoin:main":
			btc = true
		case "litecoin:main":
			ltc = true
		default:
			return nil, nil, utxo.ErrStorage
		}
	}
	if rows.Err() != nil || (!btc && !ltc) {
		return nil, nil, utxo.ErrStorage
	}
	if btc {
		bitcoin, err = configureBitcoin(ctx, db)
		if err != nil {
			return nil, nil, err
		}
	}
	if ltc {
		var source utxo.Source
		switch os.Getenv("HUETIX_M0_LITECOIN_SOURCE") {
		case "":
		case "public-pair":
			source = ltcsource.NewPublicLitecoin()
		case "public-rpcnode":
			source = ltcsource.NewPublicLitecoinRPCNode()
		case "core":
			c, e := ltcsource.NewLitecoin(btcsource.ClientConfig{Endpoint: os.Getenv("HUETIX_M0_LITECOIN_RPC"), Username: os.Getenv("HUETIX_M0_LITECOIN_RPC_USER"), Password: os.Getenv("HUETIX_M0_LITECOIN_RPC_PASSWORD")})
			if e == nil {
				source = c
			} else {
				log.Print("Litecoin Core source refused")
			}
		default:
			log.Print("Litecoin source unavailable")
		}
		litecoin, err = utxo.OpenMain(ctx, db, "litecoin:main", source, os.Getenv("HUETIX_M0_LITECOIN_ISSUANCE") == "1", os.Getenv("HUETIX_M0_LITECOIN_RESERVATIONS"))
	}
	return bitcoin, litecoin, err
}

// The Workspace install has two independently witnessed mainnet receivers.
// A project must explicitly enable each receiver. Public readers have no
// wallet access and no project data leaves the gateway on price requests.
func configuredWorkspaceRails(ctx context.Context, db *sql.DB, workers *gateway.Workers) (*utxo.Rail, *utxo.Rail, error) {
	if err := utxo.CheckAutomatic(ctx, db); err != nil {
		return nil, nil, err
	}
	bitcoinSource, litecoinSource := workers.WorkspaceCoreSource("bitcoin"), workers.WorkspaceCoreSource("litecoin")
	if bitcoinSource == nil || litecoinSource == nil {
		return nil, nil, utxo.ErrStorage
	}
	btc, err := utxo.OpenAutomatic(ctx, db, "bitcoin:main", bitcoinSource, "/run/huetix-bitcoin/receipts")
	if err != nil {
		return nil, nil, err
	}
	ltc, err := utxo.OpenAutomatic(ctx, db, "litecoin:main", litecoinSource, "/run/huetix-litecoin/receipts")
	return btc, ltc, err
}

func startUTXO(ctx context.Context, db *sql.DB, rails ...*utxo.Rail) func() {
	ctx, cancel := context.WithCancel(ctx)
	var wg sync.WaitGroup
	for _, rail := range rails {
		if rail == nil {
			continue
		}
		if rail.Automatic() {
			wg.Go(func() { rail.RunMarket(ctx) })
		}
		wg.Go(func() {
			rail.Run(ctx, func(err error) {
				log.Printf("%s block verification unavailable code=%s", rail.Method(), utxo.ScanFailureCode(err))
			})
		})
	}
	worker := delivery.Worker{Queue: delivery.UTXOQueue{DB: db}, Sender: delivery.HTTPS{}}
	wg.Go(func() { worker.Run(ctx, func(error) { log.Print("UTXO callback queue unavailable") }) })
	return func() { cancel(); wg.Wait() }
}
