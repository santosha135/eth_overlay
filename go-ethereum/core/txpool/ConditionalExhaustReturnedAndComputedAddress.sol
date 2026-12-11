// SPDX-License-Identifier: MIT
pragma solidity ^0.8.28;

// Static-analysis fixture: the address is returned by a second contract.
contract ConditionalExhaustReturnedAddress {
    function DoS(uint32 i) external {
        assembly {
            if i {
                for { let j := and(i, 3) } gt(j, 0) { j := sub(j, 1) } {
                    mstore(0x80, j)
                }
            }
            if staticcall(1000, 0x3333333333333333333333333333333333333333, 0, 0, 0x80, 32) {
                let target := mload(0x80)
                pop(staticcall(1000, target, 0, 0, 0, 0))
            }
            stop()
        }
    }
}

// Synthetic deployed address: 0x3333333333333333333333333333333333333333.
contract DummyAddressProvider {
    fallback() external {
        assembly {
            // With zero calldata argument, this computes the dummy blocklisted address.
            let target := add(
                0x1111111111111111111111111111111111111100,
                add(0x11, and(calldataload(4), 0xff))
            )
            pop(staticcall(1000, target, 0, 0, 0, 0))
            mstore(0, target)
            return(0, 32)
        }
    }
}
