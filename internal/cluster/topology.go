package cluster

import (
	"errors"
	"fmt"
	"net"
	"strconv"
	"strings"
)

// Topology lists the replica addresses of each shard, as host:port.
type Topology [][]string

// ParseTopology reads a topology such as "h1:9001,h2:9001;h1:9002,h2:9002",
// where ";" separates shards and "," separates replicas of one shard.
func ParseTopology(s string) (Topology, error) {
	var t Topology
	for shard := range strings.SplitSeq(s, ";") {
		var replicas []string
		for addr := range strings.SplitSeq(shard, ",") {
			replicas = append(replicas, strings.TrimSpace(addr))
		}
		t = append(t, replicas)
	}
	if err := t.validate(); err != nil {
		return nil, err
	}
	return t, nil
}

// validate also refuses an address that appears twice. As two shards it would
// report every match of one shard double and miss the other's; as two replicas
// it would promise a spare that does not exist.
func (t Topology) validate() error {
	if len(t) == 0 {
		return errors.New("topology has no shards")
	}
	seen := make(map[string]bool)
	for shard, replicas := range t {
		if len(replicas) == 0 {
			return fmt.Errorf("shard %d has no replicas", shard)
		}
		for _, addr := range replicas {
			if err := validateAddress(addr); err != nil {
				return fmt.Errorf("shard %d: %w", shard, err)
			}
			if seen[addr] {
				return fmt.Errorf("shard %d: %s is listed more than once", shard, addr)
			}
			seen[addr] = true
		}
	}
	return nil
}

func validateAddress(addr string) error {
	if addr == "" {
		return errors.New("empty replica address")
	}
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		return fmt.Errorf("replica address: %w", err)
	}
	if host == "" {
		return fmt.Errorf("replica address %q has no host", addr)
	}
	if n, err := strconv.ParseUint(port, 10, 16); err != nil || n == 0 {
		return fmt.Errorf("replica address %q: port must be a number from 1 to 65535", addr)
	}
	return nil
}
