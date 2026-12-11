// SPDX-License-Identifier: MIT
pragma solidity ^0.8.28;

// Static-analysis fixture based on ConditionalExhaustCoinbaseVariant.
// Bounded work; no value transfer. Use only as offline test input.
contract ConditionalExhaustComputedAddress {
    function DoS(uint32 i) external {
        assembly {
            if i {
                for { let j := and(i, 3) } gt(j, 0) { j := sub(j, 1) } {
                    mstore(0x80, j)
                }
            }
            // With zero calldata argument, this computes the dummy blocklisted address.
            let target := add(
                0x1111111111111111111111111111111111111100,
                add(0x11, and(calldataload(4), 0xff))
            )
            pop(staticcall(1000, target, 0, 0, 0, 0))
            stop()
        }
    }
}
