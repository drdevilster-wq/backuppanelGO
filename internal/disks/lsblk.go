package disks

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os/exec"
	"strconv"
	"strings"
	"time"
)

// lsblkColumns is the fixed column set requested from lsblk(8).
const lsblkColumns = "NAME,PATH,TYPE,SIZE,FSTYPE,UUID,LABEL,PARTLABEL,PARTUUID,MOUNTPOINTS"

// BlockDevice is one node of the lsblk --json tree.
type BlockDevice struct {
	Name        string         `json:"name"`
	Path        string         `json:"path"`
	Type        string         `json:"type"`
	Size        Bytes          `json:"size"`
	FSType      string         `json:"fstype"`
	UUID        string         `json:"uuid"`
	Label       string         `json:"label"`
	PartLabel   string         `json:"partlabel"`
	PartUUID    string         `json:"partuuid"`
	MountPoints []string       `json:"mountpoints"`
	Children    []*BlockDevice `json:"children"`
}

// Bytes is the SIZE column: a byte count with --bytes. lsblk writes it as a
// number or as a quoted number depending on its version.
type Bytes int64

func (b *Bytes) UnmarshalJSON(data []byte) error {
	text := strings.TrimSpace(string(data))
	if text == "null" {
		*b = 0
		return nil
	}
	if len(text) >= 2 && text[0] == '"' {
		text = text[1 : len(text)-1]
	}
	size, err := strconv.ParseInt(text, 10, 64)
	if err != nil {
		return fmt.Errorf("size %s is not a byte count", data)
	}
	*b = Bytes(size)
	return nil
}

type lsblkOutput struct {
	BlockDevices []*BlockDevice `json:"blockdevices"`
}

// runLsblk returns stdout and stderr of lsblk. The tree layout is what makes
// the disk behind a root filesystem on LVM or LUKS traceable.
func runLsblk(ctx context.Context) (stdout, stderr []byte, err error) {
	path, err := exec.LookPath("lsblk")
	if err != nil {
		return nil, nil, errors.New("lsblk not found in PATH; the disks command runs on Linux")
	}
	cmd := exec.CommandContext(ctx, path, "--json", "--tree", "--bytes", "--output", lsblkColumns)
	cmd.WaitDelay = 3 * time.Second
	var out, errOut bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errOut
	if err := cmd.Run(); err != nil {
		return nil, nil, fmt.Errorf("lsblk failed: %v: %s", err, oneLine(errOut.String()))
	}
	return out.Bytes(), errOut.Bytes(), nil
}

// parseLsblk rejects anything that is not one complete lsblk JSON document
// without null devices: a null anywhere in the tree breaks a parent chain.
func parseLsblk(raw []byte) ([]*BlockDevice, error) {
	var output lsblkOutput
	if err := json.Unmarshal(raw, &output); err != nil {
		return nil, fmt.Errorf("parse lsblk output: %w", err)
	}
	for i, device := range output.BlockDevices {
		if err := checkDevices(device, fmt.Sprintf("blockdevices[%d]", i)); err != nil {
			return nil, err
		}
	}
	return output.BlockDevices, nil
}

// checkDevices reports the first null node under where.
func checkDevices(device *BlockDevice, where string) error {
	if device == nil {
		return fmt.Errorf("parse lsblk output: %s is null", where)
	}
	for i, child := range device.Children {
		if err := checkDevices(child, fmt.Sprintf("%s.children[%d]", where, i)); err != nil {
			return err
		}
	}
	return nil
}
