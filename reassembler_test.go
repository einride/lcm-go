package lcm

import (
	"net/netip"
	"testing"

	"gotest.tools/v3/assert"
)

func TestReassembler_Add(t *testing.T) {
	message := Message{
		Channel:        "abc",
		Params:         "z=lz4",
		SequenceNumber: 1,
		Data:           make([]byte, 2*lengthOfLargestPayload),
	}
	for i := range message.Data {
		message.Data[i] = byte(i)
	}
	nextMessage := message
	nextMessage.SequenceNumber = 2
	fragments, err := message.fragments()
	assert.NilError(t, err)
	assert.Equal(t, 3, len(fragments))
	nextFragments, err := nextMessage.fragments()
	assert.NilError(t, err)
	source := fragmentSource{
		transmitter: netip.MustParseAddrPort("10.0.0.1:1234"),
		group:       netip.MustParseAddr("239.255.76.67"),
	}
	otherSource := fragmentSource{
		transmitter: netip.MustParseAddrPort("10.0.0.2:1234"),
		group:       netip.MustParseAddr("239.255.76.67"),
	}
	type arrival struct {
		source   fragmentSource
		fragment fragment
	}
	for _, tt := range []struct {
		name     string
		arrivals []arrival
		expected []Message
	}{
		{
			name: "in order",
			arrivals: []arrival{
				{source, fragments[0]},
				{source, fragments[1]},
				{source, fragments[2]},
			},
			expected: []Message{message},
		},
		{
			name: "later fragments out of order",
			arrivals: []arrival{
				{source, fragments[0]},
				{source, fragments[2]},
				{source, fragments[1]},
			},
			expected: []Message{message},
		},
		{
			name: "duplicate fragment",
			arrivals: []arrival{
				{source, fragments[0]},
				{source, fragments[1]},
				{source, fragments[1]},
				{source, fragments[2]},
			},
			expected: []Message{message},
		},
		{
			name: "first fragment last",
			arrivals: []arrival{
				{source, fragments[1]},
				{source, fragments[2]},
				{source, fragments[0]},
			},
		},
		{
			name: "message too large",
			arrivals: []arrival{
				{source, fragment{number: 0, count: 1, messageSize: lengthOfLargestFragmentBuffers + 1}},
			},
		},
		{
			name: "fragments short of message size",
			arrivals: []arrival{
				{source, fragment{number: 0, count: 1, messageSize: 100, data: make([]byte, 10)}},
			},
		},
		{
			name: "fragments overlap",
			arrivals: []arrival{
				{source, fragment{number: 0, count: 2, messageSize: 4, data: []byte{1, 2}}},
				{source, fragment{number: 1, count: 2, messageSize: 4, offset: 1, data: []byte{3, 4}}},
			},
		},
		{
			name: "later fragment lost",
			arrivals: []arrival{
				{source, fragments[0]},
				{source, fragments[2]},
				{source, nextFragments[0]},
				{source, nextFragments[1]},
				{source, nextFragments[2]},
			},
			expected: []Message{nextMessage},
		},
		{
			name: "interleaved sources",
			arrivals: []arrival{
				{source, fragments[0]},
				{otherSource, nextFragments[0]},
				{source, fragments[1]},
				{otherSource, nextFragments[1]},
				{source, fragments[2]},
				{otherSource, nextFragments[2]},
			},
			expected: []Message{message, nextMessage},
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			var r reassembler
			var actual []Message
			for _, a := range tt.arrivals {
				if m, ok := r.add(a.source, &a.fragment); ok {
					actual = append(actual, m)
				}
			}
			assert.DeepEqual(t, tt.expected, actual)
		})
	}
}

func TestReassembler_Add_Limits(t *testing.T) {
	fragmentsOf := func(m Message, count int) []fragment {
		fragments := make([]fragment, count)
		n := len(m.Data) / count
		for i := range fragments {
			fragments[i] = fragment{
				sequenceNumber: m.SequenceNumber,
				messageSize:    uint32(len(m.Data)),
				offset:         uint32(i * n),
				number:         uint16(i),
				count:          uint16(count),
				data:           m.Data[i*n : (i+1)*n],
			}
		}
		fragments[0].channel = m.Channel
		return fragments
	}
	sourceOf := func(i int) fragmentSource {
		return fragmentSource{
			transmitter: netip.AddrPortFrom(netip.MustParseAddr("10.0.0.1"), uint16(i+1)),
			group:       netip.MustParseAddr("239.255.76.67"),
		}
	}
	t.Run("length evicts least recently updated", func(t *testing.T) {
		// Two messages fit and three don't.
		messages := make([]Message, 3)
		fragments := make([][]fragment, 3)
		for i := range messages {
			messages[i] = Message{
				Channel:        "abc",
				SequenceNumber: uint32(i),
				Data:           make([]byte, lengthOfLargestFragmentBuffers/2),
			}
			fragments[i] = fragmentsOf(messages[i], 2)
		}
		var r reassembler
		var actual []uint32
		for _, a := range []struct {
			message, fragment int
		}{
			{0, 0}, {1, 0}, {2, 0}, {0, 1}, {1, 1}, {2, 1},
		} {
			if m, ok := r.add(sourceOf(a.message), &fragments[a.message][a.fragment]); ok {
				actual = append(actual, m.SequenceNumber)
			}
		}
		assert.DeepEqual(t, []uint32{0, 2}, actual)
	})
	t.Run("length charges received bytes", func(t *testing.T) {
		// First fragments claiming the largest message size don't evict a message in progress.
		message := Message{Channel: "abc", SequenceNumber: 1, Data: []byte{1, 2}}
		fragments := fragmentsOf(message, 2)
		var r reassembler
		_, ok := r.add(sourceOf(0), &fragments[0])
		assert.Assert(t, !ok)
		for i := 1; i < maxFragmentBuffers; i++ {
			f := fragment{number: 0, count: 2, messageSize: lengthOfLargestFragmentBuffers, channel: "abc"}
			_, ok := r.add(sourceOf(i), &f)
			assert.Assert(t, !ok)
		}
		m, ok := r.add(sourceOf(0), &fragments[1])
		assert.Assert(t, ok)
		assert.DeepEqual(t, message, m)
	})
	t.Run("count evicts oldest", func(t *testing.T) {
		messages := make([]Message, maxFragmentBuffers+1)
		fragments := make([][]fragment, len(messages))
		for i := range messages {
			messages[i] = Message{Channel: "abc", SequenceNumber: uint32(i), Data: []byte{1, 2}}
			fragments[i] = fragmentsOf(messages[i], 2)
		}
		var r reassembler
		for i := range messages {
			_, ok := r.add(sourceOf(i), &fragments[i][0])
			assert.Assert(t, !ok)
		}
		_, ok := r.add(sourceOf(0), &fragments[0][1])
		assert.Assert(t, !ok)
		m, ok := r.add(sourceOf(1), &fragments[1][1])
		assert.Assert(t, ok)
		assert.DeepEqual(t, messages[1], m)
	})
}
