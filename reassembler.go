package lcm

import (
	"bytes"
	"net"
	"net/netip"
)

// fragment buffer limits, the same as in the LCM reference implementation.
const (
	// lengthOfLargestFragmentBuffers is the total length in bytes of incomplete messages to buffer.
	lengthOfLargestFragmentBuffers = 1 << 24
	// maxFragmentBuffers is the number of incomplete messages to buffer.
	maxFragmentBuffers = 1000
)

// lengthOfFragmentOverhead is the length in bytes charged for buffering a fragment,
// in addition to its channel and data.
const lengthOfFragmentOverhead = 64

// fragmentSource identifies the fragments transmitted by one transmitter to one multicast group.
type fragmentSource struct {
	transmitter netip.AddrPort
	group       netip.Addr
}

func newFragmentSource(transmitter net.Addr, group net.IP) fragmentSource {
	var source fragmentSource
	if addr, ok := transmitter.(*net.UDPAddr); ok {
		source.transmitter = addr.AddrPort()
	}
	source.group, _ = netip.AddrFromSlice(group)
	return source
}

// fragmentBuffer collects the fragments of an LCM message.
type fragmentBuffer struct {
	sequenceNumber uint32
	messageSize    uint32
	count          uint16
	channel        string
	// fragments received, by fragment number.
	fragments map[uint16]bufferedFragment
	// length in bytes charged for the received fragments.
	length     int
	lastUpdate uint64
}

// bufferedFragment is the part of a fragment kept until its message is complete.
type bufferedFragment struct {
	offset uint32
	data   []byte
}

// holds reports whether f is a fragment of the message in the buffer.
func (b *fragmentBuffer) holds(f *fragment) bool {
	return b.sequenceNumber == f.sequenceNumber && b.messageSize == f.messageSize && b.count == f.count
}

// assemble the data of the message from all its fragments, if they cover it exactly.
func (b *fragmentBuffer) assemble() ([]byte, bool) {
	var end uint32
	for number := range b.count {
		f := b.fragments[number]
		if f.offset != end {
			return nil, false
		}
		end += uint32(len(f.data))
	}
	if end != b.messageSize {
		return nil, false
	}
	data := make([]byte, 0, b.messageSize)
	for number := range b.count {
		data = append(data, b.fragments[number].data...)
	}
	return data, true
}

// reassembler reassembles fragmented LCM messages.
type reassembler struct {
	buffers map[fragmentSource]*fragmentBuffer
	length  int
	updates uint64
}

// add a fragment and return the message it completes, if any.
func (r *reassembler) add(source fragmentSource, f *fragment) (Message, bool) {
	if r.buffers == nil {
		r.buffers = make(map[fragmentSource]*fragmentBuffer)
	}
	buffer, ok := r.buffers[source]
	if ok && !buffer.holds(f) {
		// Transmitters send one message at a time, so the buffered message lost fragments.
		r.remove(source)
		ok = false
	}
	if !ok {
		// Channel filters pass every later fragment, so only the first fragment starts a message.
		if f.number != 0 || f.messageSize > lengthOfLargestFragmentBuffers {
			return Message{}, false
		}
		buffer = &fragmentBuffer{
			sequenceNumber: f.sequenceNumber,
			messageSize:    f.messageSize,
			count:          f.count,
			channel:        f.channel,
			fragments:      make(map[uint16]bufferedFragment),
		}
		r.buffers[source] = buffer
	}
	if _, ok := buffer.fragments[f.number]; ok {
		return Message{}, false
	}
	// Charge for the bytes received, not the message size claimed by the transmitter.
	length := lengthOfFragmentOverhead + len(f.channel) + len(f.data)
	if buffer.length+length > lengthOfLargestFragmentBuffers {
		r.remove(source)
		return Message{}, false
	}
	r.evict(source, length)
	r.updates++
	buffer.lastUpdate = r.updates
	buffer.fragments[f.number] = bufferedFragment{offset: f.offset, data: bytes.Clone(f.data)}
	buffer.length += length
	r.length += length
	if len(buffer.fragments) < int(buffer.count) {
		return Message{}, false
	}
	r.remove(source)
	data, ok := buffer.assemble()
	if !ok {
		return Message{}, false
	}
	channel, params := split(buffer.channel, '?')
	return Message{
		Channel:        channel,
		Params:         params,
		SequenceNumber: buffer.sequenceNumber,
		Data:           data,
	}, true
}

// evict the least recently updated buffers, except the buffer of source, until length more bytes fit.
func (r *reassembler) evict(source fragmentSource, length int) {
	for len(r.buffers) > maxFragmentBuffers || r.length+length > lengthOfLargestFragmentBuffers {
		var oldestSource fragmentSource
		var oldest *fragmentBuffer
		for s, buffer := range r.buffers {
			if s != source && (oldest == nil || buffer.lastUpdate < oldest.lastUpdate) {
				oldestSource, oldest = s, buffer
			}
		}
		if oldest == nil {
			return
		}
		r.remove(oldestSource)
	}
}

func (r *reassembler) remove(source fragmentSource) {
	r.length -= r.buffers[source].length
	delete(r.buffers, source)
}
