package dialoguelab

import (
	"encoding/binary"
	"sync"

	"github.com/klauspost/compress/zstd"

	"github.com/Silo-Server/silo-server/internal/dialogue"
)

var varintEncoder = sync.OnceValues(func() (*zstd.Encoder, error) {
	return zstd.NewWriter(nil)
})

// EncodeVarint is the lab-only compact form the size run compares the stored JSON with:
// for each cue a zigzag varint of the start's change from the previous cue's
// start (milliseconds), a varint of the duration, a varint of the text's byte
// length and the UTF-8 text, all in one zstd frame.
func EncodeVarint(t dialogue.Transcript) ([]byte, error) {
	var raw []byte
	var prev int64
	for _, c := range t.Cues {
		start := c.Start.Milliseconds()
		length := max((c.End - c.Start).Milliseconds(), 0)
		raw = binary.AppendVarint(raw, start-prev)
		raw = binary.AppendUvarint(raw, uint64(length))
		raw = binary.AppendUvarint(raw, uint64(len(c.Text)))
		raw = append(raw, c.Text...)
		prev = start
	}
	enc, err := varintEncoder()
	if err != nil {
		return nil, err
	}
	return enc.EncodeAll(raw, nil), nil
}
