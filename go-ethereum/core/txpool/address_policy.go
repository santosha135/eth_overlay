package txpool

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"
	"sync/atomic"
	"github.com/ethereum/go-ethereum/log"
	"github.com/ethereum/go-ethereum/core/state"
	"github.com/ethereum/go-ethereum/common"
)

type AddressPolicyConfig struct {
	Enabled            bool     `json:"enabled"`
	RejectAnyHardcoded bool     `json:"reject_any_hardcoded"`
	RejectZeroAddress  bool     `json:"reject_zero_address"`
	Blocked            []string `json:"blocked"`
	AllowHardcoded     []string `json:"allow_hardcoded"`
	RejectExpensiveUnknownCalls bool   `json:"reject_expensive_unknown_calls"`
	GasThreshold uint64 `json:"gas_threshold"`	
}

type AddressPolicy struct {
	Enabled            bool
	RejectAnyHardcoded bool
	BlockedMap         map[common.Address]struct{}
	RejectExpensiveUnknownCalls bool
	GasThreshold uint64
}

var globalPolicy atomic.Value // stores *AddressPolicy

func SetAddressPolicy(p *AddressPolicy) { globalPolicy.Store(p) }
func GetAddressPolicy() *AddressPolicy {
	v := globalPolicy.Load()
	if v == nil {
		return nil
	}
	return v.(*AddressPolicy)
}

func LoadAddressPolicyJSON(path string) (*AddressPolicy, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var cfg AddressPolicyConfig
	if err := json.Unmarshal(b, &cfg); err != nil {
		return nil, err
	}

	p := &AddressPolicy{
		Enabled:            cfg.Enabled,
		RejectAnyHardcoded: cfg.RejectAnyHardcoded,
		BlockedMap:         make(map[common.Address]struct{}),
		RejectExpensiveUnknownCalls: cfg.RejectExpensiveUnknownCalls,
		GasThreshold:	 	cfg.GasThreshold,
	}
	for _, s := range cfg.Blocked {
		s = strings.TrimSpace(s)
		if !common.IsHexAddress(s) {
			return nil, fmt.Errorf("invalid blocked address in config: %q", s)
		}
		p.BlockedMap[common.HexToAddress(s)] = struct{}{}
	}
	return p, nil
}

func extractPush20Addresses(code []byte) []common.Address {
	var out []common.Address
	for i := 0; i < len(code); i++ {
		op := code[i]
		// PUSH1..PUSH32
		if op >= 0x60 && op <= 0x7f {
			n := int(op - 0x5f)
			if i+1+n > len(code) {
				break
			}
			if n == 20 {
				var a common.Address
				copy(a[:], code[i+1:i+1+20])
				out = append(out, a)
			}
			i += n
		}
	}
	// unique preserve order
	seen := make(map[common.Address]struct{}, len(out))
	uniq := make([]common.Address, 0, len(out))
	for _, a := range out {
		if _, ok := seen[a]; ok {
			continue
		}
		seen[a] = struct{}{}
		uniq = append(uniq, a)
	}
	return uniq
}

// CheckBytecodeBlocked returns error ONLY if a hard-coded address is in blocked list.
// If RejectAnyHardcoded == true, it rejects any PUSH20 (you will keep it false).
func (p *AddressPolicy) CheckBytecodeBlocked(code []byte) error {
	if p == nil || !p.Enabled {
		return nil
	}
	addrs := extractPush20Addresses(code)

	for _, a := range addrs {
		log.Info("Detected hardcoded address in bytecode", "address", a.Hex())
	}


	// Your requested mode: reject only if hard-coded address in blocked list
	if !p.RejectAnyHardcoded {
		for _, a := range addrs {
			_, blocked := p.BlockedMap[a] 
			log.Info("Checking detected address against blocked map",
				"detected", a.Hex(),
				"blocked", blocked,
				"blockedMapSize", len(p.BlockedMap),
			)

						
			if blocked {
				log.Warn("Rejecting bytecode due to blocked hardcoded address", "address", a.Hex())
				return fmt.Errorf("rejected: bytecode hard-codes blocked address %s", a.Hex())
			}
		}
		return nil
	}

	// Strict mode (not used by you, but kept for completeness)
	if len(addrs) > 0 {
		log.Warn("Rejecting bytecode because hardcoded addresses exist", "count", len(addrs))
		return fmt.Errorf("rejected: bytecode contains hard-coded addresses (strict mode enabled)")
	}
	return nil
}

// CheckTxAdmission enforces:
// 1) block tx.To if it is blocked (direct censorship)
// 2) if contract creation (tx.To()==nil): scan initcode for PUSH20 blocked
func (p *AddressPolicy) CheckTxAdmission(txTo *common.Address, input []byte) error {
	if p == nil || !p.Enabled {
		return nil
	}
	if txTo != nil {
		if _, blocked := p.BlockedMap[*txTo]; blocked {
			return fmt.Errorf("rejected: tx.To is blocked %s", txTo.Hex())
		}
		return nil
	}
	// creation initcode check
	if len(input) == 0 {
		return errors.New("rejected: empty initcode")
	}
	return p.CheckBytecodeBlocked(input)
}

// CheckCallTargetRuntime scans deployed runtime bytecode of `to`
// and rejects if it hard-codes any blocked address.
func (p *AddressPolicy) CheckCallTargetRuntime(st *state.StateDB, to common.Address, input []byte, gasLimit uint64,) error {
	if p == nil || !p.Enabled {
		return nil
	}

	// Direct censorship: block calling a blocked address
	if _, blocked := p.BlockedMap[to]; blocked {
		return fmt.Errorf("rejected: call target is blocked %s", to.Hex())
	}

	// If it's a contract, scan runtime bytecode
	code := st.GetCode(to)
	if len(code) == 0 {
		return nil // EOA, nothing to scan
	}
	return p.CheckRuntimeBytecodeWithLookup(code, input, gasLimit, to, st.GetCode)
}

func (p *AddressPolicy) CheckExpensiveCalls( analysis BytecodeAnalysis, gasLimit uint64) error {

	//Is the policy ative, enabled, and are we enforcing this rejection
    if p == nil || !p.Enabled || !p.RejectExpensiveUnknownCalls {
        return nil
    }

	
	//Sanity check: Make sure this a high gas transation
	if gasLimit < p.GasThreshold {
		return nil
	}

    conditionalLoop := false
    unknownCall := false

	//If there is a loop imbedded in a conditional  
    for _, loop := range analysis.Loops {
        if loop.Conditional {
            conditionalLoop = true
            break
        }
    }


	//Keep going untill we get to an unknow call
    for _, call := range analysis.Calls {
        if !call.TargetKnown {
            unknownCall = true
            continue
        }
		if call.TargetKnown {
			if _, blocked := p.BlockedMap[call.Target]; blocked {
				return fmt.Errorf("rejected: computed call target is blocked %s", call.Target.Hex(),
				)
			}
		}		
    }

	//Reject if both are true to be safe
    if conditionalLoop  && unknownCall {
        return errors.New(
            "rejected: high gas limit, conditional loop and unresolved call target",
        )
    }

    return nil
}


func (p *AddressPolicy) CheckRuntimeBytecode( code []byte, input []byte, gasLimit uint64) error {
    return p.CheckRuntimeBytecodeWithLookup(code, input, gasLimit, common.Address{}, nil)
}

func (p *AddressPolicy) CheckRuntimeBytecodeWithLookup( code []byte, input []byte, gasLimit uint64, entry common.Address, lookup func(common.Address) []byte, ) error {

    if p == nil || !p.Enabled {
        return nil
    }

    // Do a simple hardcoded-address check.
    if err := p.CheckBytecodeBlocked(code); err != nil {
        return err
    }

    // Only run the additional analysis for high-gas transactions.
    if !p.RejectExpensiveUnknownCalls || gasLimit < p.GasThreshold {
		return nil
    }
    analysis := AnalyzeBytecode(code, input)

if err := p.CheckExpensiveCalls(analysis, gasLimit); err != nil {
    return err
}

if lookup == nil {
    return nil
}

targets := make(map[common.Address]struct{})

for _, call := range analysis.Calls {
    if !call.TargetKnown || call.Target == entry {
        continue
    }

    targets[call.Target] = struct{}{}

    if len(targets) > 1 {
        return errors.New(
            "rejected: multiple external call targets",
        )
    }
}

for _, call := range analysis.Calls {
    if !call.TargetKnown || call.Target == entry {
        continue
    }

    childCode := lookup(call.Target)
    if len(childCode) == 0 {
        return nil
    }

    if err := p.CheckBytecodeBlocked(childCode); err != nil {
        return fmt.Errorf("rejected: called contract %s: %w",
            call.Target.Hex(), err)
    }

    childAnalysis := analyzeBytecode(childCode, nil, false)

    if err := p.CheckExpensiveCalls(childAnalysis, gasLimit); err != nil {
        return fmt.Errorf("rejected: called contract %s: %w",
            call.Target.Hex(), err)
    }

    return nil
}

return nil
}