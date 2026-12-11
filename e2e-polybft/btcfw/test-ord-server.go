package btcfw

import "errors"

// ErrOrdNotSupported is returned by the ord launcher: ord (the ordinals indexer) is not used by the
// Bitcoin bridge yet. The type is here so that the framework has the place for it when runes or
// inscriptions are tested.
var ErrOrdNotSupported = errors.New("ord is not supported by the bitcoin e2e framework yet")

// OrdServerConfig is the placeholder configuration of an ord server on top of a Node.
type OrdServerConfig struct {
	// Node is the regtest node ord indexes.
	Node *Node
	// HTTPPort is the port of the ord HTTP server; zero picks a free port.
	HTTPPort int
}

// OrdServer is the placeholder of an ord launcher. ResolveOrdBinary finds the binary
// (ORD_BINARY).
type OrdServer struct {
	config OrdServerConfig
}

// NewOrdServer returns an ord server placeholder. Start always fails with ErrOrdNotSupported.
func NewOrdServer(config OrdServerConfig) *OrdServer {
	return &OrdServer{config: config}
}

// Start would launch `ord --regtest server` against the node. It is not implemented.
func (o *OrdServer) Start() error {
	return ErrOrdNotSupported
}

// Stop stops the server; there is nothing to stop in the placeholder.
func (o *OrdServer) Stop() error {
	return nil
}
