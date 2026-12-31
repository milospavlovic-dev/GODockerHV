package vm

import (
	"context"
	"errors"
	"fmt"
	"slices"

	"github.com/docker/docker/client"

	"dockerhv/internal/docker"
)

// maxExtraDiskIndex only has to be more than any VM uses.
const maxExtraDiskIndex = 9999

// diskIndex gives the N of each extra disk's file.
func (r CreateRequest) diskIndex() []int {
	return docker.ExtraDiskIndex(r.ExtraDiskIndex, len(r.ExtraDiskSizes))
}

// ValidateExtraDiskIndex checks the numbers that go into the disks' file
// names and QEMU ids in start.sh: two disks with one number would be the
// same file attached twice.
func ValidateExtraDiskIndex(index []int, disks int) error {
	if len(index) == 0 {
		return nil
	}
	if len(index) != disks {
		return fmt.Errorf("%d extra disk numbers for %d extra disks", len(index), disks)
	}
	seen := map[int]bool{}
	for _, n := range index {
		if n < 1 || n > maxExtraDiskIndex || seen[n] {
			return fmt.Errorf("invalid extra disk number %d", n)
		}
		seen[n] = true
	}
	return nil
}

// ChangeExtraDisks sets the extra disks of req to the ones Modify wants.
// index names the disk each size belongs to, 0 for a new one. A kept disk
// keeps its file and its size, whichever others go; a new one gets a file
// name that isn't on the disk yet, since start.sh attaches an existing file
// as it is, and a removed disk's file stays.
func ChangeExtraDisks(ctx context.Context, cli *client.Client, node Node, req *CreateRequest, sizes []string, index []int) error {
	ops := newFileOps(ctx, cli, node, node.DisksRoot)
	return changeExtraDisks(ops, req, sizes, index)
}

func changeExtraDisks(ops fileOps, req *CreateRequest, sizes []string, index []int) error {
	have := req.diskIndex()
	if index == nil {
		// A client that doesn't send numbers: fine as long as nothing was
		// taken out, since which one it was can't be told from the sizes.
		if len(sizes) < len(have) || !slices.Equal(sizes[:len(have)], req.ExtraDiskSizes) {
			return errors.New("extra_disk_index is needed to remove an extra disk: reload the page and try again")
		}
		index = append(slices.Clone(have), make([]int, len(sizes)-len(have))...)
	}
	if len(index) != len(sizes) {
		return fmt.Errorf("%d extra disk numbers for %d extra disks", len(index), len(sizes))
	}
	next := 1
	if len(have) > 0 {
		next = slices.Max(have) + 1
	}
	newSizes, newIndex := []string{}, []int{}
	for i, n := range index {
		size := sizes[i]
		if n == 0 {
			for ; ; next++ {
				taken, err := ops.Exists(fmt.Sprintf("%s/%s-data%d.qcow2", req.Name, req.Name, next))
				if err != nil {
					return fmt.Errorf("looking for a free name for the new disk: %w", err)
				}
				if !taken {
					break
				}
			}
			n = next
			next++
		} else {
			at := slices.Index(have, n)
			if at < 0 {
				return fmt.Errorf("%s has no extra disk data%d", req.Name, n)
			}
			size = req.ExtraDiskSizes[at]
		}
		newSizes, newIndex = append(newSizes, size), append(newIndex, n)
	}
	if err := ValidateExtraDiskIndex(newIndex, len(newSizes)); err != nil {
		return err
	}
	req.ExtraDiskSizes, req.ExtraDiskIndex = newSizes, newIndex
	return nil
}
