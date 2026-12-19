package main

import (
	"bytes"
	_ "embed"
	"encoding/json"
	"github.com/ethereum/go-ethereum/common"
)

//go:embed contracts/ftteam.json
var teamArtifact []byte

//go:embed contracts/ftteam-v1.json
var legacyArtifact []byte

type artifact struct {
	Create, Code          string
	Owner, Implementation []int
}

func readArtifact() artifact { return parseArtifact(teamArtifact) }
func parseArtifact(b []byte) artifact {
	var a artifact
	if err := json.Unmarshal(b, &a); err != nil {
		panic(err)
	}
	return a
}
func teamCreation() []byte { return common.FromHex(readArtifact().Create) }
func matchesTeam(code []byte, addr, owner common.Address) bool {
	return codePinned(readArtifact(), code, addr, owner)
}
func codePinned(a artifact, code []byte, addr, owner common.Address) bool {
	want := common.FromHex(a.Code)
	if addr == (common.Address{}) || owner == (common.Address{}) || addr == owner || len(code) != len(want) || len(a.Owner) == 0 || len(a.Implementation) == 0 {
		return false
	}
	for _, i := range a.Owner {
		copy(want[i:i+32], wordAddr(owner))
	}
	for _, i := range a.Implementation {
		copy(want[i:i+32], wordAddr(addr))
	}
	return bytes.Equal(code, want)
}
func teamSeats(as []common.Address) []byte {
	buf := wordUint64(uint64(len(as)))
	for _, a := range as {
		buf = append(buf, wordAddr(a)...)
	}
	return buf
}
func teamMembers(as []common.Address, add bool) []byte {
	var n uint64
	if add {
		n = 1
	}
	return encode(selector("setMembers(address[],bool)"), wordUint64(64), wordUint64(n), teamSeats(as))
}
func teamJoin(as []common.Address) []byte {
	return encode(selector("join(address[])"), wordUint64(32), teamSeats(as))
}
