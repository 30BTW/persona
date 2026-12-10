//go:build !windows

package node

import (
	"context"
	"net"
)

func (n *Node) refreshReadonlySocket(context.Context, *socketOwner, *socketBinding) {}
func (n *Node) restrictReadonlySocket(context.Context, net.Conn) bool               { return false }
func readonlySocketRestricted(net.Conn) (bool, error)                               { return false, nil }
