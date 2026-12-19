// SPDX-License-Identifier: Apache-2.0

package bitbox02bootloader

import (
	"encoding/hex"
	"fmt"
	"testing"

	bitbox02common "github.com/BitBoxSwiss/bitbox02-api-go/api/common"
	"github.com/stretchr/testify/require"
)

// Computed independently from the signed releases using the bootloader's hash formats.
var releaseFirmwareHashes = map[bitbox02common.Product]map[uint32]string{
	bitbox02common.ProductBitBox02Multi: {
		56: "7d2f1324ba17748184602c1b80dca892f02e558b4192f404dac7d3251ab1ccf1",
		59: "198ae29f1a4868d3c2e0bf5936c43571dd73d399bd319ca3eb78146e0fac80f8",
	},
	bitbox02common.ProductBitBox02BTCOnly: {
		56: "88992c7882a99de3058298a07e768f1dfc7fe79d71f59379f8d19f7ccd85239b",
		59: "28eae7b78e94cbf2272dd0b7ce40b17d717101df216aba371f8bb96c96c03465",
	},
	bitbox02common.ProductBitBox02PlusMulti: {
		56: "7e2b9b9cc9bf28102c56cdb131df7af1252a13dfeea6d3647ae1d160ad150a74",
		59: "fbfd11f8edaad46f0a1c58b6b5d27257c244816569f63101379785f8eb074ddb",
	},
	bitbox02common.ProductBitBox02PlusBTCOnly: {
		56: "aef2f6dfe2f6ae1fc012d90511cdc2142e8cc24e1fe428445a88fedd3216eb0d",
		59: "da9b1f26ba00c041c57797b5a3f4db29ab2e3bf59169e70490dc927181f6ff86",
	},
}

// Both bundled releases must match the hashes reported by their respective bootloaders.
func TestFirmwareHashes(t *testing.T) {
	for product, versions := range releaseFirmwareHashes {
		for version, expectedHash := range versions {
			t.Run(fmt.Sprintf("%s/%d", product, version), func(t *testing.T) {
				firmware, err := nextFirmware(product, version-1)
				require.NoError(t, err)
				require.Equal(t, version, firmware.monotonicVersion)
				hash, err := firmware.firmwareHash()
				require.NoError(t, err)
				require.Equal(t, expectedHash, hex.EncodeToString(hash))
			})
		}
	}
}
