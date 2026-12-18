package mcp

import "context"

// Transport carries JSON-RPC messages between the client and one server. stdio and
// streamable HTTP are the two implementations; the client logic never knows which.
type Transport interface {
	// Send delivers one message. Anything the server sends back, now or later, arrives
	// on Recv.
	Send(ctx context.Context, msg []byte) error
	// Recv yields every message from the server. It closes when the connection ends.
	Recv() <-chan []byte
	Close() error
}

// reasoner is implemented by transports that can say why the connection ended, such as
// a crashed server's exit status and last stderr lines.
type reasoner interface {
	reason() string
}

// versioned is implemented by transports that must repeat the negotiated protocol
// version on every message (streamable HTTP does, in a header).
type versioned interface {
	setProtocolVersion(v string)
}
