package lcm

import (
	"testing"

	"golang.org/x/net/bpf"
	"gotest.tools/v3/assert"
)

func TestMessageChannelFilter(t *testing.T) {
	for _, tt := range []struct {
		name     string
		program  []bpf.Instruction
		packet   []byte
		expected int
	}{
		{
			name:    "accepted 1",
			program: messageChannelFilter("foo", "barbaz"),
			packet: []byte{
				0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, // UDP header
				0x4c, 0x43, 0x30, 0x32, // magic
				0x00, 0x00, 0x00, 0x01, // sequence number
				'f', 'o', 'o', 0, // channel
			},
			expected: 0xffff,
		},
		{
			name:    "accepted query parameters",
			program: messageChannelFilter("foo", "barbaz"),
			packet: []byte{
				0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, // UDP header
				0x4c, 0x43, 0x30, 0x32, // magic
				0x00, 0x00, 0x00, 0x01, // sequence number
				'b', 'a', 'r', 'b', 'a', 'z', '?', 'm', '=', '1', 0, // channel
			},
			expected: 0xffff,
		},
		{
			name:    "accepted 2",
			program: messageChannelFilter("foo", "barbaz"),
			packet: []byte{
				0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, // UDP header
				0x4c, 0x43, 0x30, 0x32, // magic
				0x00, 0x00, 0x00, 0x01, // sequence number
				'b', 'a', 'r', 'b', 'a', 'z', 0, 0, // channel
			},
			expected: 0xffff,
		},
		{
			name:    "accepted 3",
			program: messageChannelFilter("foo", "tutan"),
			packet: append(
				[]byte{
					0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, // UDP header
					0x4c, 0x43, 0x30, 0x32, // magic
					0x00, 0x00, 0x00, 0x01, // sequence number
				},
				[]byte("tutan\x00")..., // channel
			),
			expected: 0xffff,
		},
		{
			name:    "rejected due to wrong c1hannel",
			program: messageChannelFilter("foo", "barbaz"),
			packet: []byte{
				0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, // UDP header
				0x4c, 0x43, 0x30, 0x32, // magic
				0x00, 0x00, 0x00, 0x01, // sequence number
				'b', 'a', 'r', 0, // channel
			},
			expected: 0,
		},
		{
			name:    "rejected due to wrong header magic",
			program: messageChannelFilter("foo", "barbaz"),
			packet: []byte{
				0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, // UDP header
				0x4c, 0x43, 0x30, 0x00, // wrong magic
				0x00, 0x00, 0x00, 0x01, // sequence number
				'f', 'o', 'o', 0, // channel
			},
			expected: 0,
		},
		{
			name:    "accepted first fragment",
			program: messageChannelFilter("foo", "barbaz"),
			packet: []byte{
				0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, // UDP header
				0x4c, 0x43, 0x30, 0x33, // fragment magic
				0x00, 0x00, 0x00, 0x01, // sequence number
				0x00, 0x01, 0x00, 0x00, // message size
				0x00, 0x00, 0x00, 0x00, // fragment offset
				0x00, 0x00, // fragment number
				0x00, 0x02, // fragment count
				'b', 'a', 'r', 'b', 'a', 'z', 0, // channel
				0x01, 0x02, 0x03, // data
			},
			expected: 0xffff,
		},
		{
			name:    "accepted later fragment",
			program: messageChannelFilter("foo", "barbaz"),
			packet: []byte{
				0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, // UDP header
				0x4c, 0x43, 0x30, 0x33, // fragment magic
				0x00, 0x00, 0x00, 0x01, // sequence number
				0x00, 0x01, 0x00, 0x00, // message size
				0x00, 0x00, 0xff, 0xc9, // fragment offset
				0x00, 0x01, // fragment number
				0x00, 0x02, // fragment count
				0x01, 0x02, 0x03, // data
			},
			expected: 0xffff,
		},
		{
			name:    "rejected first fragment due to wrong channel",
			program: messageChannelFilter("foo", "barbaz"),
			packet: []byte{
				0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, // UDP header
				0x4c, 0x43, 0x30, 0x33, // fragment magic
				0x00, 0x00, 0x00, 0x01, // sequence number
				0x00, 0x01, 0x00, 0x00, // message size
				0x00, 0x00, 0x00, 0x00, // fragment offset
				0x00, 0x00, // fragment number
				0x00, 0x02, // fragment count
				'b', 'a', 'r', 0, // channel
				0x01, 0x02, 0x03, // data
			},
			expected: 0,
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			vm, err := bpf.NewVM(tt.program)
			assert.NilError(t, err)
			n, err := vm.Run(tt.packet)
			assert.NilError(t, err)
			assert.Equal(t, tt.expected, n)
		})
	}
}

func TestMessageFilter(t *testing.T) {
	for _, tt := range []struct {
		name     string
		packet   []byte
		expected int
	}{
		{
			name: "accepted short message",
			packet: []byte{
				0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, // UDP header
				0x4c, 0x43, 0x30, 0x32, // magic
				0x00, 0x00, 0x00, 0x01, // sequence number
				'f', 'o', 'o', 0, // channel
			},
			expected: 0xffff,
		},
		{
			name: "accepted fragment",
			packet: []byte{
				0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, // UDP header
				0x4c, 0x43, 0x30, 0x33, // fragment magic
				0x00, 0x00, 0x00, 0x01, // sequence number
				0x00, 0x01, 0x00, 0x00, // message size
				0x00, 0x00, 0xff, 0xc9, // fragment offset
				0x00, 0x01, // fragment number
				0x00, 0x02, // fragment count
				0x01, 0x02, 0x03, // data
			},
			expected: 0xffff,
		},
		{
			name: "rejected due to wrong header magic",
			packet: []byte{
				0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, // UDP header
				0x4c, 0x43, 0x30, 0x00, // wrong magic
				0x00, 0x00, 0x00, 0x01, // sequence number
				'f', 'o', 'o', 0, // channel
			},
			expected: 0,
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			vm, err := bpf.NewVM(messageFilter())
			assert.NilError(t, err)
			n, err := vm.Run(tt.packet)
			assert.NilError(t, err)
			assert.Equal(t, tt.expected, n)
		})
	}
}
