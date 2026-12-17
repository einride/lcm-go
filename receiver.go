package lcm

import (
	"context"
	"fmt"
	"net"
	"runtime"
	"strings"
	"time"

	"go.einride.tech/lcm/compression/lcmlz4"
	"golang.org/x/net/bpf"
	"golang.org/x/net/ipv4"
	"google.golang.org/protobuf/proto"
)

// Decompressor is an interface for an LCM message decompressor.
type Decompressor interface {
	Decompress(data []byte) ([]byte, error)
}

// ListenMulticastUDP returns a Receiver configured with the provided options.
func ListenMulticastUDP(ctx context.Context, receiverOpts ...ReceiverOption) (*Receiver, error) {
	opts := defaultReceiverOptions()
	for _, receiverOpt := range receiverOpts {
		receiverOpt(opts)
	}
	var listenConfig net.ListenConfig
	// wildcard address prefix for all administratively-scoped (local) multicast addresses
	packetConn, err := listenConfig.ListenPacket(ctx, "udp4", fmt.Sprintf("239.0.0.0:%d", opts.port))
	if err != nil {
		return nil, fmt.Errorf("opening packet listener: %w", err)
	}
	udpConn := packetConn.(*net.UDPConn)
	if err := udpConn.SetReadBuffer(opts.bufferSizeBytes); err != nil {
		return nil, fmt.Errorf("setting read buffer: %w", err)
	}
	conn := ipv4.NewPacketConn(udpConn)
	if len(opts.ips) == 0 {
		opts.ips = append(opts.ips, DefaultMulticastIP())
	}
	rx := &Receiver{
		conn:          conn,
		opts:          opts,
		protoMessages: make(map[string]proto.Message),
		decompressors: map[string]Decompressor{"z=lz4": lcmlz4.NewDecompressor()},
	}
	if opts.interfaceName != "" {
		ifi, err := net.InterfaceByName(opts.interfaceName)
		if err != nil {
			return nil, fmt.Errorf("getting %s interface by name: %w", opts.interfaceName, err)
		}
		if ifi.Flags&net.FlagMulticast == 0 {
			return nil, fmt.Errorf("interface %s is not a multicast interface", ifi.Name)
		}
		if ifi.Flags&net.FlagUp == 0 {
			return nil, fmt.Errorf("interface %s is not up", ifi.Name)
		}
		rx.ifi = ifi
	}
	for _, ip := range opts.ips {
		// from: https://godoc.org/golang.org/x/net/ipv4#hdr-Multicasting
		//
		// Note that the service port for transport layer protocol does not matter with this operation as joining
		// groups affects only network and link layer protocols, such as IPv4 and Ethernet.
		if err := conn.JoinGroup(rx.ifi, &net.UDPAddr{IP: ip}); err != nil {
			return nil, fmt.Errorf("joining multicast group: IP %v: %w", ip, err)
		}
	}
	// contralFlags are the control flags used to configure the LCM connection.
	const controlFlags = ipv4.FlagInterface | ipv4.FlagDst | ipv4.FlagSrc
	if err := conn.SetControlMessage(controlFlags, true); err != nil {
		return nil, fmt.Errorf("setting control message: %w", err)
	}
	if runtime.GOOS == "linux" && len(opts.bpfProgram) > 0 && len(opts.bpfProgram) < 256 {
		rawBPFInstructions, err := bpf.Assemble(opts.bpfProgram)
		if err != nil {
			return nil, fmt.Errorf("assembling bpf: %w", err)
		}
		if err := conn.SetBPF(rawBPFInstructions); err != nil {
			return nil, fmt.Errorf("setting bpf: %w", err)
		}
	}
	for _, msg := range opts.protos {
		// TODO: Should we perform validation here?
		name := msg.ProtoReflect().Descriptor().FullName()
		rx.protoMessages[string(name)] = proto.Clone(msg)
	}
	// allocate memory for batch reads
	for i := 0; i < opts.batchSize; i++ {
		rx.messageBuf = append(rx.messageBuf, ipv4.Message{
			Buffers: [][]byte{
				make([]byte, lengthOfLargestUDPMessage),
			},
			OOB: ipv4.NewControlMessage(controlFlags),
		})
	}
	return rx, nil
}

// Receiver represents an LCM Receiver instance.
//
// Not thread-safe.
type Receiver struct {
	opts            *receiverOptions
	conn            *ipv4.PacketConn
	ifi             *net.Interface
	messageBuf      []ipv4.Message
	messageBufSize  int
	messageBufIndex int
	currMessage     Message
	currFragment    fragment
	reassembler     reassembler
	dstAddr         net.IP
	srcAddr         net.IP
	ifIndex         int
	protoMessages   map[string]proto.Message
	protoMessage    proto.Message
	decompressors   map[string]Decompressor
}

// Receive an LCM message.
//
// Receive blocks until a message arrives, ctx is canceled, or its deadline expires.
func (r *Receiver) Receive(ctx context.Context) error {
	r.protoMessage = nil
	for {
		complete, err := r.receiveDatagram(ctx)
		if err != nil {
			return err
		}
		if complete {
			break
		}
	}
	params := strings.Split(r.currMessage.Params, "&")
	if len(params) > 1 {
		return fmt.Errorf("receive multiple query params not supported")
	}
	if decompressor, ok := r.decompressors[params[0]]; ok {
		data, err := decompressor.Decompress(r.currMessage.Data)
		if err != nil {
			return fmt.Errorf("decompressor on LCM: %w", err)
		}
		r.currMessage.Data = data
	}
	return nil
}

// receiveDatagram receives a datagram and reports whether it completed a message.
func (r *Receiver) receiveDatagram(ctx context.Context) (bool, error) {
	if r.messageBufIndex >= r.messageBufSize {
		r.messageBufIndex = 0
		n, err := r.read(ctx)
		if err != nil {
			return false, err
		}
		r.messageBufSize = n
	}
	curr := r.messageBuf[r.messageBufIndex]
	r.messageBufIndex++
	var cm ipv4.ControlMessage
	if err := cm.Parse(curr.OOB[:curr.NN]); err != nil {
		return false, fmt.Errorf("receive on LCM: %w", err)
	}
	r.srcAddr = cm.Src
	r.dstAddr = cm.Dst
	r.ifIndex = cm.IfIndex
	data := curr.Buffers[0][:curr.N]
	if !isFragment(data) {
		if err := r.currMessage.unmarshal(data); err != nil {
			return false, fmt.Errorf("receive on LCM: %w", err)
		}
		return true, nil
	}
	if err := r.currFragment.unmarshal(data); err != nil {
		return false, fmt.Errorf("receive on LCM: %w", err)
	}
	message, ok := r.reassembler.add(newFragmentSource(curr.Addr, cm.Dst), &r.currFragment)
	if !ok {
		return false, nil
	}
	r.currMessage = message
	return true, nil
}

func (r *Receiver) read(ctx context.Context) (int, error) {
	// start background routine that terminates in-progress read if
	// context is canceled.
	waitDone := make(chan struct{})
	done := make(chan struct{})
	go func() {
		defer close(done)
		select {
		case <-ctx.Done():
			// force the connection to terminate in-progress reads by setting a deadline
			// in the past.
			_ = r.conn.SetReadDeadline(time.Unix(1, 0))
		case <-waitDone:
			// read finished naturally, nothing to do.
		}
	}()
	n, err := r.conn.ReadBatch(r.messageBuf, 0)

	// clean up - shut down background thread
	close(waitDone)
	<-done
	// reset the read deadline (ie. no read deadline).
	_ = r.conn.SetReadDeadline(time.Time{})

	if err != nil {
		// The read failed because context was canceled and the read terminated,
		// return that error.
		if ctx.Err() != nil {
			return n, fmt.Errorf("receive on LCM: %w", ctx.Err())
		}
		return n, fmt.Errorf("receive on LCM: %w", err)
	}
	return n, nil
}

// Receive a proto LCM message. The channel is assumed to be a fully-qualified message name.
func (r *Receiver) ReceiveProto(ctx context.Context) error {
	if err := r.Receive(ctx); err != nil {
		return err
	}
	protoMessage, ok := r.protoMessages[r.currMessage.Channel]
	if !ok {
		return nil // ignore messages we aren't listening to
	}
	if err := proto.Unmarshal(r.currMessage.Data, protoMessage); err != nil {
		return fmt.Errorf("receive proto %s on LCM: %w", r.currMessage.Channel, err)
	}
	r.protoMessage = protoMessage
	return nil
}

// ProtoMessage returns the last received proto message.
func (r *Receiver) ProtoMessage() proto.Message {
	return r.protoMessage
}

// Message returns the last received message.
func (r *Receiver) Message() *Message {
	return &r.currMessage
}

// SourceAddress returns the source address of the last received message.
func (r *Receiver) SourceAddress() net.IP {
	return r.srcAddr
}

// DestinationAddress returns the destination address of the last received message.
func (r *Receiver) DestinationAddress() net.IP {
	return r.dstAddr
}

// InterfaceIndex returns the interface index of the last received message.
func (r *Receiver) InterfaceIndex() int {
	return r.ifIndex
}

// Close the receiver connection after leaving all joined multicast groups.
func (r *Receiver) Close() error {
	for _, ip := range r.opts.ips {
		if err := r.conn.LeaveGroup(r.ifi, &net.UDPAddr{IP: ip}); err != nil {
			return fmt.Errorf("close LCM receiver: %w", err)
		}
	}
	return r.conn.Close()
}
