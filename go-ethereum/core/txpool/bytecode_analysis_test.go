package txpool

import (
	"bytes"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/crypto"
	"github.com/ethereum/go-ethereum/log"
	"github.com/xuri/excelize/v2"
)

const evaluationRuns = 1000

// TestBytecodePolicyInput expects every selected contract to be rejected.
// Compile once, smoke-test once, then time 1000 combined policy checks.
func TestBytecodePolicyInput(t *testing.T) {
	codes := evaluationInput(t)
	if len(codes) == 0 {
		t.Skip("supply Solidity source, a Solidity file, or a hex bytecode file")
	}
	if name := os.Getenv("ETHSHIELD_BENCH_BLOCKED_ADDRESS"); !common.IsHexAddress(name) {
		t.Fatal("set ETHSHIELD_BENCH_BLOCKED_ADDRESS to the test blocklisted address")
	}
	policy := &AddressPolicy{
		Enabled: true,
		BlockedMap: map[common.Address]struct{}{
			common.HexToAddress(os.Getenv("ETHSHIELD_BENCH_BLOCKED_ADDRESS")): {},
		},
		RejectExpensiveUnknownCalls: true,
		GasThreshold: evaluationUint(t, "ETHSHIELD_BENCH_GAS_THRESHOLD", 100_000),
	}
	gas := evaluationUint(t, "ETHSHIELD_BENCH_GAS", 1_000_000)
	input := evaluationHex(t, os.Getenv("ETHSHIELD_BENCH_CALLDATA"))

	// Optional synthetic deployed addresses for the existing one-level lookup.
	var mapping map[string]string
	if raw := os.Getenv("ETHSHIELD_BENCH_CONTRACT_ADDRESSES"); raw != "" {
		if err := json.Unmarshal([]byte(raw), &mapping); err != nil {
			t.Fatal(err)
		}
	}
	addresses := map[string]common.Address{}
	deployed := map[common.Address][]byte{}
	for name, value := range mapping {
		if len(codes[name]) == 0 || !common.IsHexAddress(value) {
			t.Fatalf("invalid contract/address mapping: %s = %s", name, value)
		}
		addr := common.HexToAddress(value)
		if addr == (common.Address{}) || deployed[addr] != nil {
			t.Fatalf("zero or duplicate mapped address: %s", value)
		}
		addresses[name], deployed[addr] = addr, codes[name]
	}
	lookup := func(addr common.Address) []byte { return deployed[addr] }

	var names []string
	selected := os.Getenv("ETHSHIELD_BENCH_CONTRACT")
	for name := range codes {
		if selected == "" || name == selected {
			names = append(names, name)
		}
	}
	if len(names) == 0 {
		t.Fatalf("unknown input contract %q", selected)
	}
	sort.Strings(names)
	var metrics []PolicyMetric
	for _, name := range names {
		t.Run(name, func(t *testing.T) {
			code, entry := codes[name], addresses[name]
			if entry == (common.Address{}) {
				entry = common.BytesToAddress(crypto.Keccak256([]byte(name)))
			}
			check := func() error {
				return policy.CheckRuntimeBytecodeWithLookup(code, input, gas, entry, lookup)
			}
			if err := check(); err == nil {
				t.Fatal("smoke test FAILED: expected policy rejection; skipping timings")
			} else {
				t.Logf("smoke test PASSED: %v", err)
			}
			rows := make([]PolicyMetric, 0, evaluationRuns)
			for i := 0; i < evaluationRuns; i++ {
				start := time.Now()
				err := check()
				end := time.Now()
				if err == nil {
					t.Fatalf("expected rejection on repetition %d", i+1)
				}
				duration := end.Sub(start)
				rows = append(rows, PolicyMetric{
					TxHash: crypto.Keccak256Hash([]byte(fmt.Sprintf("%s:%d", name, i+1))).Hex(),
					StartTimeUTC: start.UTC(), EndTimeUTC: end.UTC(),
					TotalPolicyDuration: duration,
					BytecodeStart: start, BytecodeEnd: end, BytecodeDuration: duration,
					CodeSize: len(code), TxTo: entry.Hex(), OperationType: "CONTRACT_INTERACTION",
					CheckType: "runtime_bytecode", Status: "CENSORED_REJECTED", Reason: err.Error(),
				})
			}
			metrics = append(metrics, rows...)
			t.Logf("completed %d timed checks (address %s, %d runtime bytes)", evaluationRuns, entry.Hex(), len(code))
		})
	}
	if len(metrics) == 0 {
		return
	}
	// Use the production metrics writer after timing: no node or testnet needed.
	path := os.Getenv("ETHSHIELD_BENCH_METRICS")
	if path == "" {
		path = "bytecode_policy_evaluation.xlsx"
	}
	if err := ensureMetricDirectory(path); err != nil {
		t.Fatal(err)
	}
	pool := &TxPool{
		policyMetricsCh: make(chan PolicyMetric, len(metrics)),
		policyMetricsDone: make(chan struct{}),
	}
	go pool.policyMetricsWriter(path)
	for _, m := range metrics {
		pool.recordPolicyMetric(m)
		log.Info("Transaction censorship check",
			"hash", m.TxHash, "checkType", m.CheckType, "codeSize", m.CodeSize,
			"policyDurationUs", m.TotalPolicyDuration.Microseconds(),
			"bytecodeDurationUs", m.BytecodeDuration.Microseconds(),
			"status", m.Status, "reason", m.Reason)
	}
	close(pool.policyMetricsCh)
	<-pool.policyMetricsDone
	f, err := excelize.OpenFile(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	rows, err := f.GetRows("policy_metrics")
	if err != nil || len(rows) != len(metrics)+1 {
		t.Fatalf("metrics output incomplete: got %d rows, expected %d, error: %v",
			len(rows), len(metrics)+1, err)
	}
	t.Logf("saved %d measurements to %s", len(metrics), path)
}

func evaluationUint(t *testing.T, key string, fallback uint64) uint64 {
	t.Helper()
	if raw := os.Getenv(key); raw != "" {
		value, err := strconv.ParseUint(raw, 10, 64)
		if err != nil {
			t.Fatalf("%s: %v", key, err)
		}
		return value
	}
	return fallback
}

func evaluationHex(t *testing.T, value string) []byte {
	t.Helper()
	value = strings.TrimSpace(value)
	value = strings.TrimPrefix(strings.TrimPrefix(value, "0x"), "0X")
	code, err := hex.DecodeString(value)
	if err != nil {
		t.Fatal(err)
	}
	return code
}

// Compile any supplied Solidity source with solc, or read precompiled runtime hex.
func evaluationInput(t *testing.T) map[string][]byte {
	t.Helper()
	file, source := os.Getenv("ETHSHIELD_BENCH_SOLIDITY_FILE"), os.Getenv("ETHSHIELD_BENCH_SOLIDITY_SOURCE")
	raw := os.Getenv("ETHSHIELD_BENCH_BYTECODE")
	if (file != "" && source != "") || (raw != "" && (file != "" || source != "")) {
		t.Fatal("supply only one input")
	}
	if raw != "" {
		data, err := os.ReadFile(raw)
		if err != nil {
			t.Fatal(err)
		}
		code := evaluationHex(t, string(data))
		if len(code) == 0 {
			t.Fatal("empty runtime bytecode")
		}
		return map[string][]byte{"Custom": code}
	}
	if file == "" && source == "" {
		return nil
	}
	name, base := "Input.sol", ""
	if file != "" {
		absolute, err := filepath.Abs(file)
		if err != nil {
			t.Fatal(err)
		}
		data, err := os.ReadFile(absolute)
		if err != nil {
			t.Fatal(err)
		}
		name, base, source = filepath.Base(absolute), filepath.Dir(absolute), string(data)
	}
	request, err := json.Marshal(map[string]interface{}{
		"language": "Solidity",
		"sources": map[string]interface{}{name: map[string]string{"content": source}},
		"settings": map[string]interface{}{
			"optimizer": map[string]interface{}{"enabled": os.Getenv("ETHSHIELD_SOLC_OPTIMIZE") == "1", "runs": 200},
			"outputSelection": map[string]map[string][]string{"*": {"*": {"evm.deployedBytecode.object"}}},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	compiler := os.Getenv("ETHSHIELD_SOLC")
	if compiler == "" {
		compiler = "solc"
	}
	args := []string{"--standard-json"}
	if base != "" {
		args = append(args, "--base-path", base)
	}
	cmd := exec.Command(compiler, args...)
	cmd.Stdin = bytes.NewReader(request)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	output, err := cmd.Output()
	if err != nil {
		t.Fatalf("solc: %v: %s", err, stderr.String())
	}
	var result struct {
		Errors []struct { Severity, FormattedMessage string }
		Contracts map[string]map[string]struct {
			EVM struct { DeployedBytecode struct { Object string } }
		}
	}
	if err := json.Unmarshal(output, &result); err != nil {
		t.Fatal(err)
	}
	for _, diagnostic := range result.Errors {
		if diagnostic.Severity == "error" {
			t.Fatal(diagnostic.FormattedMessage)
		}
	}
	codes := map[string][]byte{}
	for file, contracts := range result.Contracts {
		for name, contract := range contracts {
			if object := contract.EVM.DeployedBytecode.Object; object != "" {
				codes[file+":"+name] = evaluationHex(t, object)
			}
		}
	}
	if len(codes) == 0 {
		t.Fatal("no compiled runtime bytecode")
	}
	return codes
}
