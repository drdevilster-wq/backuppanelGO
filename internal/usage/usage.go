// Package usage describes logical file sizes, counting each regular directory entry.
package usage

import "errors"

var ErrKey = errors.New("SSH key requires review")
var ErrRead = errors.New("cannot read source")

type Totals struct {
	Bytes       uint64 `json:"bytes,string"`
	Files       uint64 `json:"files,string"`
	Directories uint64 `json:"directories,string"`
}
