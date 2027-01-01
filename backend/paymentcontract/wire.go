package paymentcontract

type TradeType string

const UsdtBep20 TradeType = "usdt.bep20"
const (
	OrderStatusWaiting  = 1
	OrderStatusSuccess  = 2
	OrderStatusExpired  = 3
	OrderStatusCanceled = 4
)

func BSCUSDTNetwork() any {
	return struct {
		Alias   string `json:"alias"`
		Name    string `json:"name"`
		Crypto  string `json:"crypto"`
		Network string `json:"network"`
	}{"USDT・BEP20", "Bsc", "USDT", "bsc"}
}
