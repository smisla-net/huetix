package utxo

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/btcsuite/btcd/btcutil/bech32"
	"github.com/smisla-net/huetix/backend/gateway/ltcsource"
)

const firstLitecoinRegtestMWEBHeight = 432

func TestLitecoinCoreMWEBPostgres(t *testing.T) {
	if os.Getenv("HUETIX_LITECOIN_MWEB_DISPOSABLE") != "regtest-installed" {
		t.Skip("requires disposable PostgreSQL with the current schema and isolated Litecoin Core MWEB regtest")
	}
	testUTXOCorePostgres(t, coreFixtureProfile{
		name: "Litecoin with active MWEB", method: Litecoin, network: ltcsource.NetworkRegtest,
		asset: "LTC", hrp: "rltc", binary: ltcFixtureCore, digest: ltcFixtureCoreSHA,
		version: 210508, window: 24, mweb: true,
	})
}

func litecoinMiningAddress(t *testing.T, hrp string) string {
	t.Helper()
	// P2WSH OP_TRUE is used exclusively for disposable regtest funding.
	witness := sha256.Sum256([]byte{0x51})
	words, err := bech32.ConvertBits(witness[:], 8, 5, true)
	bitcoinOK(t, "encode the mining script", err)
	address, err := bech32.Encode(hrp, append([]byte{0}, words...))
	bitcoinOK(t, "encode the Litecoin mining address", err)
	return address
}

// Follow Litecoin Core v0.21.5.8 test_framework/ltc_util.py setup_mweb_chain.
// A separate miner runs before the reader, sharing only chainstate. Keep its
// one-use wallet outside the node data directory and accessible to the miner
// RPC identity alone. The real observer later boots with disablewallet=1.
func (n *fixtureCore) activateMWEB(t *testing.T, ctx context.Context, base string) {
	t.Helper()
	walletDir := t.TempDir()
	miner := *n
	miner.config = filepath.Join(n.dir, "miner.conf")
	miner.driverPassword = rand.Text()
	miner.scannerPassword = ""
	base = strings.Replace(base, "disablewallet=1\n", "disablewallet=0\n", 1)
	base += "walletdir=" + walletDir + "\n"
	base += fixtureRPCConfig("fixture_driver", miner.driverPassword,
		"getblockchaininfo,getnetworkinfo,createwallet,getnewaddress,sendtoaddress,getrawmempool,generatetoaddress,getblock")
	bitcoinOK(t, "write isolated miner config", os.WriteFile(miner.config, []byte(base), 0600))
	t.Cleanup(func() { miner.stop(t) })
	miner.boot(t, ctx)
	miner.mustRPC(t, ctx, "createwallet", []any{"regtest-mweb-miner"}, nil)

	// Keep two mature, keyless coinbases for the ordinary A/B payment.
	miner.generateLitecoinBlocks(t, ctx, litecoinMiningAddress(t, n.profile.hrp), 2)
	var miningAddress string
	miner.mustRPC(t, ctx, "getnewaddress", []any{"", "bech32"}, &miningAddress)
	if !strings.HasPrefix(miningAddress, "rltc1q") {
		t.Fatal("miner returned a wrong-network funding address")
	}
	miner.generateLitecoinBlocks(t, ctx, miningAddress, firstLitecoinRegtestMWEBHeight-1-2)

	var mwebAddress, pegIn string
	miner.mustRPC(t, ctx, "getnewaddress", []any{"", "mweb"}, &mwebAddress)
	miner.mustRPC(t, ctx, "sendtoaddress", []any{mwebAddress, 1}, &pegIn)
	var pool []string
	miner.mustRPC(t, ctx, "getrawmempool", nil, &pool)
	if !hashRE.MatchString(pegIn) || len(pool) != 1 || pool[0] != pegIn {
		t.Fatal("expected one pending regtest MWEB peg-in")
	}
	activation := miner.generateLitecoinBlocks(t, ctx, miningAddress, 1)
	proof := miner.mwebBlockEvidence(t, ctx, activation)
	if proof.Height != firstLitecoinRegtestMWEBHeight {
		t.Fatal("unexpected first Litecoin MWEB block height")
	}
	found := false
	for _, tx := range proof.Transactions[1 : len(proof.Transactions)-1] {
		found = found || tx.ID == pegIn
	}
	if !found {
		t.Fatal("first regtest MWEB block did not include its peg-in")
	}
	miner.stop(t)
	if t.Failed() {
		t.FailNow()
	}
	t.Log("Litecoin Core activated MWEB with one regtest peg-in before starting the wallet-disabled observer")
}

func (n *fixtureCore) generateLitecoinBlocks(t *testing.T, ctx context.Context, address string, count int) string {
	t.Helper()
	var last string
	for count > 0 {
		want := min(25, count)
		var blocks []string
		n.mustRPC(t, ctx, "generatetoaddress", []any{want, address}, &blocks)
		if len(blocks) != want || !hashRE.MatchString(blocks[want-1]) {
			t.Fatal("Litecoin fixture did not mine the expected batch")
		}
		last = blocks[want-1]
		count -= want
	}
	return last
}

type mwebFixtureBlock struct {
	Height       uint64 `json:"height"`
	Transactions []struct {
		ID      string `json:"txid"`
		Outputs []struct {
			Script struct {
				Hex string `json:"hex"`
			} `json:"scriptPubKey"`
		} `json:"vout"`
	} `json:"tx"`
	Extension *struct {
		Height uint64 `json:"height"`
		Hash   string `json:"hash"`
	} `json:"mweb"`
}

func (n *fixtureCore) mwebBlockEvidence(t *testing.T, ctx context.Context, blockHash string) mwebFixtureBlock {
	t.Helper()
	var block mwebFixtureBlock
	n.mustRPC(t, ctx, "getblock", []any{blockHash, 2}, &block)
	if block.Extension == nil || block.Height != block.Extension.Height ||
		!hashRE.MatchString(block.Extension.Hash) || len(block.Transactions) < 3 {
		t.Fatal("expected an active Litecoin MWEB block with ordinary transactions")
	}
	hogEx := block.Transactions[len(block.Transactions)-1]
	if !hashRE.MatchString(hogEx.ID) || len(hogEx.Outputs) == 0 || hogEx.Outputs[0].Script.Hex != "5820"+block.Extension.Hash {
		t.Fatal("active block did not contain the expected HogEx commitment")
	}
	return block
}

func (n *fixtureCore) checkMWEBTransparentPayment(t *testing.T, ctx context.Context, reader Source, blockHash string, invoices []Invoice, txid string) {
	t.Helper()
	proof := n.mwebBlockEvidence(t, ctx, blockHash)
	block, err := reader.ReadBlock(ctx, proof.Height)
	bitcoinOK(t, "decode real MWEB block through read-only client", err)
	if block.Hash != blockHash || len(block.Outputs) != len(invoices) {
		t.Fatalf("active MWEB block exposed %d candidates, want %d", len(block.Outputs), len(invoices))
	}
	for i, invoice := range invoices {
		output := block.Outputs[i]
		if output.Outpoint.TxID != txid || output.Outpoint.Vout != uint32(i) ||
			output.Outpoint.Network != ltcsource.NetworkRegtest || output.Coinbase ||
			output.Satoshis != uint64(invoice.Atoms) || output.ScriptPubKey != invoice.Script {
			t.Fatalf("candidate %d was not the expected ordinary regtest output", i)
		}
	}
	t.Log("The read-only observer exposed both ordinary outputs and omitted the MWEB extension and HogEx")
}
