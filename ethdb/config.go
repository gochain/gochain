// Copyright 2017 The go-ethereum Authors
// This file is part of the go-ethereum library.
//
// The go-ethereum library is free software: you can redistribute it and/or modify
// it under the terms of the GNU Lesser General Public License as published by
// the Free Software Foundation, either version 3 of the License, or
// (at your option) any later version.
//
// The go-ethereum library is distributed in the hope that it will be useful,
// but WITHOUT ANY WARRANTY; without even the implied warranty of
// MERCHANTABILITY or FITNESS FOR A PARTICULAR PURPOSE. See the
// GNU Lesser General Public License for more details.
//
// You should have received a copy of the GNU Lesser General Public License
// along with the go-ethereum library. If not, see <http://www.gnu.org/licenses/>.

package ethdb

// Configuration defaults.
const (
	DefaultMaxOpenSegmentCount = 10
)

type Config struct {
	// S3 archive options
	Endpoint        string `toml:",omitempty"`
	Bucket          string `toml:",omitempty"`
	AccessKeyID     string `toml:",omitempty"`
	SecretAccessKey string `toml:",omitempty"`

	// Per-table LRU cache settings.
	MaxOpenSegmentCount int `toml:",omitempty"`

	// Minimum number of mutable LDB segments retained per partitioned table before compaction.
	MinMutableSegmentCount int `toml:",omitempty"`
}

// NewConfig returns a new instance of Config with defaults set.
func NewConfig() Config {
	return Config{
		MaxOpenSegmentCount:    DefaultMaxOpenSegmentCount,
		MinMutableSegmentCount: DefaultMinMutableSegmentCount,
	}
}
