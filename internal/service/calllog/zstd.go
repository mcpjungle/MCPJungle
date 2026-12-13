package calllog

import (
	"sync"

	"github.com/klauspost/compress/zstd"
)

var (
	zstdOnce sync.Once
	zstdEnc  *zstd.Encoder
	zstdDec  *zstd.Decoder
)

func initZstd() {
	zstdOnce.Do(func() {
		var err error
		zstdEnc, err = zstd.NewWriter(nil, zstd.WithEncoderLevel(zstd.SpeedDefault))
		if err != nil {
			panic("failed to initialize zstd encoder: " + err.Error())
		}
		zstdDec, err = zstd.NewReader(nil)
		if err != nil {
			panic("failed to initialize zstd decoder: " + err.Error())
		}
	})
}

// CompressZstd compresses a string payload into zstd bytes.
func CompressZstd(s string) []byte {
	if s == "" {
		return nil
	}
	initZstd()
	return zstdEnc.EncodeAll([]byte(s), make([]byte, 0, len(s)/2))
}

// DecompressZstd decompresses zstd bytes back to string.
func DecompressZstd(data []byte) string {
	if len(data) == 0 {
		return ""
	}
	initZstd()
	out, err := zstdDec.DecodeAll(data, nil)
	if err != nil {
		// Fallback to raw string if legacy/uncompressed data was stored.
		return string(data)
	}
	return string(out)
}
