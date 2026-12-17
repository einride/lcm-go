package lcm

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
)

// fragmentMessageMagic is the uint32 magic number signifying a fragment of a large LCM message.
const fragmentMessageMagic = 0x4c433033

// fragment structure constants.
const (
	indexOfMessageSize     = indexOfSequenceNumber + lengthOfSequenceNumber
	lengthOfMessageSize    = 4
	indexOfFragmentOffset  = indexOfMessageSize + lengthOfMessageSize
	lengthOfFragmentOffset = 4
	indexOfFragmentNumber  = indexOfFragmentOffset + lengthOfFragmentOffset
	lengthOfFragmentNumber = 2
	indexOfFragmentCount   = indexOfFragmentNumber + lengthOfFragmentNumber
	lengthOfFragmentCount  = 2
	indexOfFragmentPayload = indexOfFragmentCount + lengthOfFragmentCount
)

// fragment size limits.
const (
	// lengthOfLargestFragmentPayload is the length in bytes of the largest channel and data in a fragment.
	lengthOfLargestFragmentPayload = lengthOfLargestPayload - (indexOfFragmentPayload - indexOfChannel)
	// lengthOfLargestFragmentedMessage is the length in bytes of the largest data in a fragmented message,
	// the same as in the LCM reference implementation.
	lengthOfLargestFragmentedMessage = 1 << 28
)

// fragment is a part of an LCM message too large for a single datagram.
type fragment struct {
	sequenceNumber uint32
	messageSize    uint32
	offset         uint32
	number         uint16
	count          uint16
	// channel, with params, is only carried by the first fragment.
	channel string
	data    []byte
}

// isFragment reports whether data is a fragment of an LCM message.
func isFragment(data []byte) bool {
	return len(data) >= lengthOfHeaderMagic &&
		binary.BigEndian.Uint32(data[indexOfHeaderMagic:]) == fragmentMessageMagic
}

// fragments splits an LCM message into fragments that each fit in a single datagram.
func (m *Message) fragments() ([]fragment, error) {
	channel := m.rawChannel()
	if len(channel) > lengthOfLongestChannel {
		return nil, fmt.Errorf("channel too long: %v bytes", len(channel))
	}
	if len(m.Data) > lengthOfLargestFragmentedMessage {
		return nil, fmt.Errorf("data too long: %v bytes", len(m.Data))
	}
	payloadSize := len(channel) + 1 + len(m.Data)
	fragments := make([]fragment, (payloadSize+lengthOfLargestFragmentPayload-1)/lengthOfLargestFragmentPayload)
	capacity := lengthOfLargestFragmentPayload - len(channel) - 1
	var offset int
	for i := range fragments {
		end := min(offset+capacity, len(m.Data))
		fragments[i] = fragment{
			sequenceNumber: m.SequenceNumber,
			messageSize:    uint32(len(m.Data)),
			offset:         uint32(offset),
			number:         uint16(i),
			count:          uint16(len(fragments)),
			data:           m.Data[offset:end],
		}
		offset = end
		capacity = lengthOfLargestFragmentPayload
	}
	fragments[0].channel = channel
	return fragments, nil
}

// marshal a fragment and return its length in bytes.
func (f *fragment) marshal(b []byte) int {
	binary.BigEndian.PutUint32(b[indexOfHeaderMagic:], fragmentMessageMagic)
	binary.BigEndian.PutUint32(b[indexOfSequenceNumber:], f.sequenceNumber)
	binary.BigEndian.PutUint32(b[indexOfMessageSize:], f.messageSize)
	binary.BigEndian.PutUint32(b[indexOfFragmentOffset:], f.offset)
	binary.BigEndian.PutUint16(b[indexOfFragmentNumber:], f.number)
	binary.BigEndian.PutUint16(b[indexOfFragmentCount:], f.count)
	n := indexOfFragmentPayload
	if f.number == 0 {
		n += copy(b[n:], f.channel)
		b[n] = 0
		n++
	}
	return n + copy(b[n:], f.data)
}

// unmarshal a fragment.
func (f *fragment) unmarshal(data []byte) error {
	if len(data) < indexOfFragmentPayload {
		return fmt.Errorf("insufficient data: %v bytes", len(data))
	}
	header := binary.BigEndian.Uint32(data[indexOfHeaderMagic:])
	if header != fragmentMessageMagic {
		return fmt.Errorf("wrong header magic: 0x%x", header)
	}
	f.sequenceNumber = binary.BigEndian.Uint32(data[indexOfSequenceNumber:])
	f.messageSize = binary.BigEndian.Uint32(data[indexOfMessageSize:])
	f.offset = binary.BigEndian.Uint32(data[indexOfFragmentOffset:])
	f.number = binary.BigEndian.Uint16(data[indexOfFragmentNumber:])
	f.count = binary.BigEndian.Uint16(data[indexOfFragmentCount:])
	f.channel = ""
	f.data = data[indexOfFragmentPayload:]
	if f.number == 0 {
		offsetOfNullByte := bytes.IndexByte(f.data, 0)
		if offsetOfNullByte == -1 {
			return errors.New("invalid channel: not null-terminated")
		}
		f.channel = string(f.data[:offsetOfNullByte])
		f.data = f.data[offsetOfNullByte+1:]
	}
	if f.number >= f.count {
		return fmt.Errorf("invalid fragment number: %v of %v fragments", f.number, f.count)
	}
	if f.offset > f.messageSize || uint32(len(f.data)) > f.messageSize-f.offset {
		return fmt.Errorf(
			"fragment out of bounds: %v bytes at offset %v of %v bytes", len(f.data), f.offset, f.messageSize,
		)
	}
	return nil
}
