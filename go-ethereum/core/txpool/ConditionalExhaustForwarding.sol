// SPDX-License-Identifier: MIT
pragma solidity ^0.8.28;

// Static-analysis fixture: the entry contract only invokes the second contract.
contract ConditionalExhaustForwarding {
    function DoS(uint32) external {
        assembly {
            calldatacopy(0, 0, calldatasize())
            pop(staticcall(1000, 0x2222222222222222222222222222222222222222, 0, calldatasize(), 0, 0))
            stop()
        }
    }
}

// Bounded analogue of ConditionalExhaustCoinbaseVariant.
// Synthetic deployed address: 0x2222222222222222222222222222222222222222.
contract DummyConditionalExhaust {
    function DoS(uint32 i) external {
        assembly {
            if i {
                for { let j := and(i, 3) } gt(j, 0) { j := sub(j, 1) } {
                    mstore(0x80, j)
                }
            }
            pop(staticcall(1000, 0x1111111111111111111111111111111111111111, 0, 0, 0, 0))
            stop()
        }
    }
}
