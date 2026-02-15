package main

import (
	"context"
	"crypto/ecdsa"
	"flag"
	"fmt"
	"log"
	"math/big"
	"os"
	"time"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/core/types"
	"github.com/ethereum/go-ethereum/crypto"
	"github.com/ethereum/go-ethereum/ethclient"
	"github.com/joho/godotenv"
)

func main() {
	modeFlag := flag.String("mode", "", "operation mode: lookup, or transfer")
	blockNumberFlag := flag.Uint64("number", 0, "block number to query (0 means skip)")
	toAddrHexFlag := flag.String("to", "", "recipient address (required for send mode)")
	amountEthFlag := flag.Float64("amount", 0, "amount in ETH (required for send mode)")
	flag.Parse()

	if *modeFlag == "" {
		log.Fatal("You must specify mode")
	}

	err := godotenv.Load(".env")
	if err != nil {
		log.Fatalf("Error loading env file: %v", err)
	}

	rpcURL := os.Getenv("ETH_RPC_URL")
	if rpcURL == "" {
		log.Fatal("ETH_RPC_URL is not set")
	}

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	client, err := ethclient.DialContext(ctx, rpcURL)
	if err != nil {
		log.Fatalf("failed to connect to Ethereum node: %v", err)
	}
	defer client.Close()

	switch *modeFlag {
	case "lookup":
		handleLookup(ctx, client, *blockNumberFlag)
	case "transfer":
		handleTransfer(ctx, client, *toAddrHexFlag, *amountEthFlag)
	default:
		log.Fatalf("unknown mode: %s (use: balance, transfer, or parse-event)", *modeFlag)
	}

}

func handleLookup(ctx context.Context, client *ethclient.Client, blockNumber uint64) {
	if blockNumber == 0 {
		log.Fatalf("block number must exist")
	}

	if blockNumber > 0 {
		num := big.NewInt(0).SetUint64(blockNumber)
		block, err := client.BlockByNumber(ctx, num)
		if err != nil {
			log.Fatalf("failed to get block %d: %v", blockNumber, err)
		}

		fmt.Printf("Hash         : %s\n", block.Hash().Hex())
		blockTime := time.Unix(int64(block.Time()), 0)
		fmt.Printf("Time         : %s\n", blockTime.Format(time.RFC3339))
		txCount := len(block.Transactions())
		fmt.Printf("Tx Count     : %d\n", txCount)
	}
}

func handleTransfer(ctx context.Context, client *ethclient.Client, toAddrHex string, amountEth float64) {
	if toAddrHex == "" || amountEth <= 0 {
		log.Fatal("send mode requires --to and --amount flags")
	}

	privKeyHex := os.Getenv("SENDER_PRIVATE_KEY")
	if privKeyHex == "" {
		log.Fatal("SENDER_PRIVATE_KEY is not set (required for send mode)")
	}

	// 解析私钥
	privKey, err := crypto.HexToECDSA(trim0x(privKeyHex))
	if err != nil {
		log.Fatalf("invalid private key: %v", err)
	}

	// 获取发送方地址
	publicKey := privKey.Public()
	publicKeyECDSA, ok := publicKey.(*ecdsa.PublicKey)
	if !ok {
		log.Fatal("error casting public key to ECDSA")
	}
	fromAddr := crypto.PubkeyToAddress(*publicKeyECDSA)
	toAddr := common.HexToAddress(toAddrHex)

	// 获取链 ID
	chainID, err := client.ChainID(ctx)
	if err != nil {
		log.Fatalf("failed to get chain id: %v", err)
	}
	fmt.Printf("chain ID: %s\n", chainID.String())

	// 获取 nonce
	nonce, err := client.PendingNonceAt(ctx, fromAddr)
	if err != nil {
		log.Fatalf("failed to get nonce: %v", err)
	}
	fmt.Printf("nonce: %d\n", nonce)

	// 获取建议的 Gas 价格（使用 EIP-1559 动态费用）
	gasTipCap, err := client.SuggestGasTipCap(ctx)
	if err != nil {
		log.Fatalf("failed to get gas tip cap: %v", err)
	}
	fmt.Printf("gasTipCap: %s\n", gasTipCap.String())

	// 获取 base fee，计算 fee cap
	header, err := client.HeaderByNumber(ctx, nil)
	if err != nil {
		log.Fatalf("failed to get header: %v", err)
	}

	baseFee := header.BaseFee
	fmt.Printf("baseFee: %s\n", baseFee.String())
	if baseFee == nil {
		// 如果不支持 EIP-1559，使用传统 gas price
		gasPrice, err := client.SuggestGasPrice(ctx)
		if err != nil {
			log.Fatalf("failed to get gas price: %v", err)
		}
		baseFee = gasPrice
		fmt.Printf("traditional baseFee: %s\n", gasPrice.String())
	}

	// fee cap = base fee * 2 + tip cap（简单策略）
	gasFeeCap := new(big.Int).Add(
		new(big.Int).Mul(baseFee, big.NewInt(2)),
		gasTipCap,
	)
	fmt.Printf("gasFeeCap: %s\n", gasFeeCap.String())

	// 估算 Gas Limit（普通转账固定为 21000）
	gasLimit := uint64(21000)
	fmt.Printf("gasLimit: %d\n", gasLimit)

	// 转换 ETH 金额为 Wei
	// amountEth * 1e18
	amountWei := new(big.Float).Mul(
		big.NewFloat(amountEth),
		big.NewFloat(1e18),
	)
	valueWei, _ := amountWei.Int(nil)
	fmt.Printf("valueWei: %s\n", valueWei.String())

	// 检查余额是否足够
	balance, err := client.BalanceAt(ctx, fromAddr, nil)
	if err != nil {
		log.Fatalf("failed to get balance: %v", err)
	}
	fmt.Printf("balance: %s\n", balance.String())

	// 计算总费用：value + gasFeeCap * gasLimit
	totalCost := new(big.Int).Add(
		valueWei,
		new(big.Int).Mul(gasFeeCap, big.NewInt(int64(gasLimit))),
	)
	fmt.Printf("totalCost: %s\n", totalCost.String())

	if balance.Cmp(totalCost) < 0 {
		log.Fatalf("insufficient balance: have %s wei, need %s wei", balance.String(), totalCost.String())
	}

	// 构造交易（EIP-1559 动态费用交易）
	txData := &types.DynamicFeeTx{
		ChainID:   chainID,
		Nonce:     nonce,
		GasTipCap: gasTipCap,
		GasFeeCap: gasFeeCap,
		Gas:       gasLimit,
		To:        &toAddr,
		Value:     valueWei,
		Data:      nil,
	}
	tx := types.NewTx(txData)

	// 签名交易
	signer := types.NewLondonSigner(chainID)
	signedTx, err := types.SignTx(tx, signer, privKey)
	if err != nil {
		log.Fatalf("failed to sign transaction: %v", err)
	}

	// 发送交易
	if err := client.SendTransaction(ctx, signedTx); err != nil {
		log.Fatalf("failed to send transaction: %v", err)
	}

	fmt.Printf("Tx Hash: %s\n", signedTx.Hash().Hex())
}

// trim0x 移除十六进制字符串前缀 "0x"
func trim0x(s string) string {
	if len(s) >= 2 && s[:2] == "0x" {
		return s[2:]
	}
	return s
}
