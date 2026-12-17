package lcm

import (
	"strings"
	"testing"

	"github.com/google/go-cmp/cmp"
	"gotest.tools/v3/assert"
)

func TestFragment_MarshalUnmarshal(t *testing.T) {
	for _, tt := range []struct {
		msg      string
		data     []byte
		fragment fragment
	}{
		{
			msg: "first fragment",
			data: []byte{
				0x4c, 0x43, 0x30, 0x33, // fragment header magic
				0x12, 0x34, 0x56, 0x78, // sequence number
				0x00, 0x00, 0x00, 0x05, // message size
				0x00, 0x00, 0x00, 0x00, // fragment offset
				0x00, 0x00, // fragment number
				0x00, 0x02, // fragment count
				'a', 'b', 'c', '?', 'z', '=', 'l', 'z', '4', 0x00, // channel
				0x01, 0x02, 0x03, // payload
			},
			fragment: fragment{
				sequenceNumber: 0x12345678,
				messageSize:    5,
				offset:         0,
				number:         0,
				count:          2,
				channel:        "abc?z=lz4",
				data:           []byte{0x01, 0x02, 0x03},
			},
		},
		{
			msg: "later fragment",
			data: []byte{
				0x4c, 0x43, 0x30, 0x33, // fragment header magic
				0x12, 0x34, 0x56, 0x78, // sequence number
				0x00, 0x00, 0x00, 0x05, // message size
				0x00, 0x00, 0x00, 0x03, // fragment offset
				0x00, 0x01, // fragment number
				0x00, 0x02, // fragment count
				0x04, 0x05, // payload
			},
			fragment: fragment{
				sequenceNumber: 0x12345678,
				messageSize:    5,
				offset:         3,
				number:         1,
				count:          2,
				data:           []byte{0x04, 0x05},
			},
		},
	} {
		t.Run(tt.msg, func(t *testing.T) {
			t.Run("marshal", func(t *testing.T) {
				var data [lengthOfLargestUDPMessage]byte
				n := tt.fragment.marshal(data[:])
				assert.DeepEqual(t, tt.data, data[:n])
			})
			t.Run("unmarshal", func(t *testing.T) {
				var f fragment
				assert.NilError(t, f.unmarshal(tt.data))
				assert.DeepEqual(t, tt.fragment, f, cmp.AllowUnexported(fragment{}))
			})
		})
	}
}

func TestFragment_Unmarshal_Errors(t *testing.T) {
	for _, tt := range []struct {
		msg  string
		data []byte
		err  string
	}{
		{
			msg: "invalid size",
			data: []byte{
				0x4c, 0x43, 0x30, 0x33, // fragment header magic
				0x12, 0x34, 0x56, 0x78, // sequence number
				0x00, 0x00, 0x00, 0x05, // message size
				0x00, 0x00, 0x00, 0x00, // fragment offset
				0x00, 0x00, // fragment number
				0x00, // fragment count (missing byte)
			},
			err: "insufficient data: 19 bytes",
		},
		{
			msg: "invalid channel",
			data: []byte{
				0x4c, 0x43, 0x30, 0x33, // fragment header magic
				0x12, 0x34, 0x56, 0x78, // sequence number
				0x00, 0x00, 0x00, 0x05, // message size
				0x00, 0x00, 0x00, 0x00, // fragment offset
				0x00, 0x00, // fragment number
				0x00, 0x02, // fragment count
				'a', 'b', 'c', // channel (missing null byte)
			},
			err: "invalid channel: not null-terminated",
		},
		{
			msg: "invalid fragment number",
			data: []byte{
				0x4c, 0x43, 0x30, 0x33, // fragment header magic
				0x12, 0x34, 0x56, 0x78, // sequence number
				0x00, 0x00, 0x00, 0x05, // message size
				0x00, 0x00, 0x00, 0x03, // fragment offset
				0x00, 0x02, // fragment number
				0x00, 0x02, // fragment count
				0x04, 0x05, // payload
			},
			err: "invalid fragment number: 2 of 2 fragments",
		},
		{
			msg: "payload out of bounds",
			data: []byte{
				0x4c, 0x43, 0x30, 0x33, // fragment header magic
				0x12, 0x34, 0x56, 0x78, // sequence number
				0x00, 0x00, 0x00, 0x05, // message size
				0x00, 0x00, 0x00, 0x04, // fragment offset
				0x00, 0x01, // fragment number
				0x00, 0x02, // fragment count
				0x04, 0x05, // payload
			},
			err: "fragment out of bounds: 2 bytes at offset 4 of 5 bytes",
		},
	} {
		t.Run(tt.msg, func(t *testing.T) {
			var f fragment
			err := f.unmarshal(tt.data)
			assert.Assert(t, err != nil)
			assert.Equal(t, tt.err, err.Error())
		})
	}
}

func TestMessage_Fragments(t *testing.T) {
	t.Run("split", func(t *testing.T) {
		message := Message{
			Channel:        "abc",
			Params:         "z=lz4",
			SequenceNumber: 0x12345678,
			Data:           make([]byte, 2*lengthOfLargestPayload),
		}
		for i := range message.Data {
			message.Data[i] = byte(i)
		}
		fragments, err := message.fragments()
		assert.NilError(t, err)
		assert.Equal(t, "abc?z=lz4", fragments[0].channel)
		var data []byte
		for i := range fragments {
			var b [lengthOfLargestUDPMessage]byte
			n := fragments[i].marshal(b[:])
			assert.Assert(t, n <= lengthOfHeaderMagic+lengthOfSequenceNumber+lengthOfLargestPayload)
			data = append(data, fragments[i].data...)
		}
		assert.DeepEqual(t, message.Data, data)
	})
	t.Run("channel too long", func(t *testing.T) {
		message := Message{
			Channel: strings.Repeat("a", lengthOfLongestChannel),
			Params:  "z=lz4",
			Data:    make([]byte, 2*lengthOfLargestPayload),
		}
		_, err := message.fragments()
		assert.Error(t, err, "channel too long: 69 bytes")
	})
}
