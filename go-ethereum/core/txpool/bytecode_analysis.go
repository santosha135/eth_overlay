package txpool

import (
    "github.com/ethereum/go-ethereum/common"
    "github.com/ethereum/go-ethereum/core/vm"
    "github.com/holiman/uint256"
)

type LoopInfo struct {
    StartPC        int
    EndPC          int
    Conditional    bool
}

type JumpInfo struct {
    FromPC      int
    ToPC        int
    Conditional bool
}

type CallInfo struct {
    PC          int
    Target      common.Address
    TargetKnown bool
}

type BytecodeAnalysis struct {
    Loops []LoopInfo
    Calls []CallInfo
}

type Instruction struct {
    PC      int
    Opcode  vm.OpCode
    Operand []byte
}

type StackValue struct {
    Known bool
    Value uint256.Int
}

func decodeInstructions(code []byte) []Instruction {
    instructions := make([]Instruction, 0)

    for pc := 0; pc < len(code); {
        instruction := Instruction{
            PC:     pc,
            Opcode: vm.OpCode(code[pc]),
        }

        pc++

        if instruction.Opcode >= vm.PUSH1 && instruction.Opcode <= vm.PUSH32 {

            size := int(instruction.Opcode-vm.PUSH1) + 1
            if pc+size > len(code) {
                break
            }

            instruction.Operand = code[pc : pc+size]
            pc += size
        }

        instructions = append(instructions, instruction)
    }

    return instructions
}

func AnalyzeBytecode(code []byte, input []byte) BytecodeAnalysis {
    return analyzeBytecode(code, input, true)
}

func analyzeBytecode(code []byte, input []byte, inputKnown bool) BytecodeAnalysis {
    analysis := BytecodeAnalysis{}
    instructions := decodeInstructions(code)

    var stack []StackValue
    var jumps []JumpInfo

    // Record valid jump destinations.
    destinations := make(map[int]bool)

    for _, instruction := range instructions {
        if instruction.Opcode == vm.JUMPDEST {
            destinations[instruction.PC] = true
        }
    }

    push := func(value StackValue) {
        stack = append(stack, value)
    }

    pop := func() StackValue {
        if len(stack) == 0 {
            return StackValue{}
        }

        value := stack[len(stack)-1]
        stack = stack[:len(stack)-1]
        return value
    }

    peek := func(depth int) StackValue {
        index := len(stack) - 1 - depth

        if index < 0 {
            return StackValue{}
        }

        return stack[index]
    }

    for _, instruction := range instructions {
        op := instruction.Opcode

        switch {

        // Start a new block conservatively.
        case op == vm.JUMPDEST:
            stack = nil

        // Load constants onto the abstract stack.
        case op >= vm.PUSH0 && op <= vm.PUSH32:
            var value uint256.Int
            value.SetBytes(instruction.Operand)

            push(StackValue{
                Known: true,
                Value: value,
            })

        case op == vm.POP:
            pop()

        // Duplicate stack values.
        case op >= vm.DUP1 && op <= vm.DUP16:
            depth := int(op - vm.DUP1)
            push(peek(depth))

        // Swap stack values.
        case op >= vm.SWAP1 && op <= vm.SWAP16:
            depth := int(op-vm.SWAP1) + 1

            if len(stack) > depth {
                top := len(stack) - 1
                stack[top], stack[top-depth] =
                    stack[top-depth], stack[top]
            } else {
                stack = nil
            }

        // Resolve arguments supplied through calldata.
        case op == vm.CALLDATALOAD:
            offset := pop()

	if !inputKnown || !offset.Known {
                push(StackValue{})
                continue
            }

            var word [32]byte

            if offset.Value.IsUint64() {
                position := offset.Value.Uint64()

                if position < uint64(len(input)) {
                    copy(word[:], input[int(position):])
                }
            }

            var value uint256.Int
            value.SetBytes(word[:])

            push(StackValue{
                Known: true,
                Value: value,
            })

        // Resolve basic arithmetic and bitwise operations.
        case op == vm.ADD || op == vm.SUB ||
            op == vm.MUL || op == vm.DIV ||
            op == vm.AND || op == vm.OR ||
            op == vm.XOR:

            a := pop()
            b := pop()

            if !a.Known || !b.Known {
                push(StackValue{})
                continue
            }

            var result uint256.Int

            switch op {
            case vm.ADD:
                result.Add(&a.Value, &b.Value)
            case vm.SUB:
                result.Sub(&a.Value, &b.Value)
            case vm.MUL:
                result.Mul(&a.Value, &b.Value)
            case vm.DIV:
                result.Div(&a.Value, &b.Value)
            case vm.AND:
                result.And(&a.Value, &b.Value)
            case vm.OR:
                result.Or(&a.Value, &b.Value)
            case vm.XOR:
                result.Xor(&a.Value, &b.Value)
            }

            push(StackValue{
                Known: true,
                Value: result,
            })

        // Preserve stack behaviour for comparisons.
        case op == vm.LT || op == vm.GT || op == vm.EQ:
            pop()
            pop()
            push(StackValue{})

        case op == vm.ISZERO:
            pop()
            push(StackValue{})

        // Record jumps.
        case op == vm.JUMP || op == vm.JUMPI:
            target := pop()

            if op == vm.JUMPI {
                pop()
            }

            if target.Known &&
                target.Value.IsUint64() &&
                target.Value.Uint64() < uint64(len(code)) {

                destination := int(target.Value.Uint64())

                if destinations[destination] {
                    jumps = append(jumps, JumpInfo{
                        FromPC:      instruction.PC,
                        ToPC:        destination,
                        Conditional: op == vm.JUMPI,
                    })
                }
            }

            stack = nil

	case op == vm.GAS:
    		push(StackValue{})

        // Inspect external call destinations.
        case op == vm.CALL || op == vm.CALLCODE ||
            op == vm.DELEGATECALL || op == vm.STATICCALL:

            target := peek(1)

            call := CallInfo{
                PC:          instruction.PC,
                TargetKnown: target.Known,
            }

            if target.Known {
                call.Target = common.Address(
                    target.Value.Bytes20(),
                )
            }

            analysis.Calls = append(analysis.Calls, call)

            // Consume call arguments.
            arguments := 6

            if op == vm.CALL || op == vm.CALLCODE {
                arguments = 7
            }

            for i := 0; i < arguments; i++ {
                pop()
            }

            // Call result is unknown.
            push(StackValue{})

        default:
            // Do not retain potentially incorrect stack values
            // across instructions we do not model.
            stack = nil
        }
    }

    analysis.Loops = detectConditionalLoops(jumps, len(code))

    return analysis
}

func detectConditionalLoops(jumps []JumpInfo, codeSize int) []LoopInfo {
    var loops []LoopInfo

    // Record forward conditional jump destinations.
    conditionalTargets := make([]int, codeSize)

    for _, jump := range jumps {
        if jump.Conditional && jump.ToPC > jump.FromPC {
            if jump.ToPC > conditionalTargets[jump.FromPC] {
                conditionalTargets[jump.FromPC] = jump.ToPC
            }
        }
    }

    // Build prefix maximums to avoid repeatedly scanning branches.
    maxTarget := 0

    for i := range conditionalTargets {
        if conditionalTargets[i] > maxTarget {
            maxTarget = conditionalTargets[i]
        }

        conditionalTargets[i] = maxTarget
    }

    for _, jump := range jumps {

        // Only backward jumps are potential loops.
        if jump.ToPC >= jump.FromPC {
            continue
        }

        conditional := jump.Conditional

        // Check for a conditional branch that jumps past the loop.
        if conditionalTargets[jump.FromPC] > jump.FromPC {
            conditional = true
        }

        loops = append(loops, LoopInfo{
            StartPC:     jump.ToPC,
            EndPC:       jump.FromPC,
            Conditional: conditional,
        })
    }

    return loops
}