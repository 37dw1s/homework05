package main

import (
	"context"
	"crypto/ecdsa"
	"fmt"
	"log"
	"math/big"
	"os"
	"strings"
	"time"

	"github.com/ethereum/go-ethereum"
	"github.com/ethereum/go-ethereum/accounts/abi"
	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/core/types"
	"github.com/ethereum/go-ethereum/crypto"
	"github.com/ethereum/go-ethereum/ethclient"
	"github.com/joho/godotenv"
)

func main() {
	err := godotenv.Load(".env")
	if err != nil {
		log.Fatalf("Error loading env file: %v", err)
	}

	ctx := context.Background()

	rpc := mustEnv("SEPOLIA_RPC_URL")
	addr := common.HexToAddress(mustEnv("COUNTER_ADDRESS"))
	priv := mustEnv("SEPOLIA_PRIVATE_KEY")

	client, err := ethclient.DialContext(ctx, rpc)
	if err != nil {
		log.Fatal(err)
	}

	parsedABI, err := loadABI("Counter.abi.json")
	if err != nil {
		log.Fatal(err)
	}

	pk, err := crypto.HexToECDSA(trim0x(priv))
	if err != nil {
		log.Fatal(err)
	}

	// 读
	before, err := getCounterX(ctx, client, parsedABI, addr)
	if err != nil {
		log.Fatal(err)
	}
	fmt.Println("x(before) =", before)

	// 写：incBy(5)
	txHash, err := sendIncBy(ctx, client, parsedABI, addr, pk, big.NewInt(5))
	if err != nil {
		log.Fatal(err)
	}
	fmt.Println("tx =", txHash.Hex())

	receipt, err := waitMined(ctx, client, txHash)
	if err != nil {
		log.Fatal(err)
	}
	fmt.Println("mined status =", receipt.Status)

	// 再读
	after, err := getCounterX(ctx, client, parsedABI, addr)
	if err != nil {
		log.Fatal(err)
	}
	fmt.Println("x(after)  =", after)
}

func mustEnv(k string) string {
	v := os.Getenv(k)
	if v == "" {
		log.Fatalf("missing env %s", k)
	}
	return v
}
func trim0x(s string) string { return strings.TrimPrefix(strings.TrimPrefix(s, "0x"), "0X") }

func loadABI(path string) (abi.ABI, error) {
	abiBytes, err := os.ReadFile(path)
	if err != nil {
		return abi.ABI{}, err
	}
	return abi.JSON(strings.NewReader(string(abiBytes)))
}

func getCounterX(
	ctx context.Context,
	client *ethclient.Client,
	parsedABI abi.ABI,
	contractAddr common.Address,
) (*big.Int, error) {

	// 编码 x() 调用数据
	data, err := parsedABI.Pack("x")
	if err != nil {
		return nil, fmt.Errorf("failed to pack x data: %w", err)
	}

	callMsg := ethereum.CallMsg{
		To:   &contractAddr,
		Data: data,
	}

	// 执行只读调用（latest）
	output, err := client.CallContract(ctx, callMsg, nil)
	if err != nil {
		return nil, fmt.Errorf("failed to call x: %w", err)
	}

	// 解码返回值：x() returns (uint256)
	outs, err := parsedABI.Unpack("x", output)
	if err != nil {
		return nil, fmt.Errorf("failed to unpack x output: %w", err)
	}
	if len(outs) != 1 {
		return nil, fmt.Errorf("unexpected outputs len=%d", len(outs))
	}

	val, ok := outs[0].(*big.Int)
	if !ok {
		return nil, fmt.Errorf("unexpected type %T", outs[0])
	}
	return val, nil
}

func sendInc(
	ctx context.Context,
	client *ethclient.Client,
	parsedABI abi.ABI,
	contractAddr common.Address,
	privateKey *ecdsa.PrivateKey,
) (common.Hash, error) {

	from := crypto.PubkeyToAddress(privateKey.PublicKey)

	chainID, err := client.ChainID(ctx)
	if err != nil {
		return common.Hash{}, err
	}

	nonce, err := client.PendingNonceAt(ctx, from)
	if err != nil {
		return common.Hash{}, err
	}

	// calldata: inc()
	data, err := parsedABI.Pack("inc")
	if err != nil {
		return common.Hash{}, fmt.Errorf("pack inc: %w", err)
	}

	// 估算 gas
	msg := ethereum.CallMsg{
		From: from,
		To:   &contractAddr,
		Data: data,
	}
	gasLimit, err := client.EstimateGas(ctx, msg)
	if err != nil {
		return common.Hash{}, fmt.Errorf("estimate gas: %w", err)
	}

	// EIP-1559 费用
	tipCap, err := client.SuggestGasTipCap(ctx)
	if err != nil {
		return common.Hash{}, fmt.Errorf("tip cap: %w", err)
	}
	head, err := client.HeaderByNumber(ctx, nil)
	if err != nil {
		return common.Hash{}, fmt.Errorf("header: %w", err)
	}
	feeCap := new(big.Int).Add(
		new(big.Int).Mul(head.BaseFee, big.NewInt(2)),
		tipCap,
	)

	tx := types.NewTx(&types.DynamicFeeTx{
		ChainID:   chainID,
		Nonce:     nonce,
		To:        &contractAddr,
		Value:     big.NewInt(0),
		Gas:       gasLimit,
		GasTipCap: tipCap,
		GasFeeCap: feeCap,
		Data:      data,
	})

	signedTx, err := types.SignTx(tx, types.NewLondonSigner(chainID), privateKey)
	if err != nil {
		return common.Hash{}, fmt.Errorf("sign: %w", err)
	}

	if err := client.SendTransaction(ctx, signedTx); err != nil {
		return common.Hash{}, fmt.Errorf("send tx: %w", err)
	}

	return signedTx.Hash(), nil
}

func sendIncBy(
	ctx context.Context,
	client *ethclient.Client,
	parsedABI abi.ABI,
	contractAddr common.Address,
	privateKey *ecdsa.PrivateKey,
	by *big.Int,
) (common.Hash, error) {

	from := crypto.PubkeyToAddress(privateKey.PublicKey)

	chainID, err := client.ChainID(ctx)
	if err != nil {
		return common.Hash{}, err
	}

	nonce, err := client.PendingNonceAt(ctx, from)
	if err != nil {
		return common.Hash{}, err
	}

	data, err := parsedABI.Pack("incBy", by)
	if err != nil {
		return common.Hash{}, fmt.Errorf("pack incBy: %w", err)
	}

	msg := ethereum.CallMsg{From: from, To: &contractAddr, Data: data}
	gasLimit, err := client.EstimateGas(ctx, msg)
	if err != nil {
		return common.Hash{}, fmt.Errorf("estimate gas: %w", err)
	}

	tipCap, err := client.SuggestGasTipCap(ctx)
	if err != nil {
		return common.Hash{}, fmt.Errorf("tip cap: %w", err)
	}
	head, err := client.HeaderByNumber(ctx, nil)
	if err != nil {
		return common.Hash{}, fmt.Errorf("header: %w", err)
	}
	feeCap := new(big.Int).Add(new(big.Int).Mul(head.BaseFee, big.NewInt(2)), tipCap)

	tx := types.NewTx(&types.DynamicFeeTx{
		ChainID:   chainID,
		Nonce:     nonce,
		To:        &contractAddr,
		Value:     big.NewInt(0),
		Gas:       gasLimit,
		GasTipCap: tipCap,
		GasFeeCap: feeCap,
		Data:      data,
	})

	signedTx, err := types.SignTx(tx, types.NewLondonSigner(chainID), privateKey)
	if err != nil {
		return common.Hash{}, fmt.Errorf("sign: %w", err)
	}
	if err := client.SendTransaction(ctx, signedTx); err != nil {
		return common.Hash{}, fmt.Errorf("send tx: %w", err)
	}

	return signedTx.Hash(), nil
}

func waitMined(ctx context.Context, client *ethclient.Client, h common.Hash) (*types.Receipt, error) {
	for {
		r, err := client.TransactionReceipt(ctx, h)
		if err == nil && r != nil {
			return r, nil
		}
		time.Sleep(2 * time.Second)
	}
}
