package vcdiff

import (
	"fmt"
	"math/bits"
)

type fgkNode struct {
	weight uint64
	parent int
	left   int
	right  int
	order  int
	symbol int
}

type fgkDecoder struct {
	nodes     [511]fgkNode
	order     [511]int
	leaves    [256]int
	next      int
	zero      int
	remaining int
}

func (d *fgkDecoder) swap(first int, second int) {
	first_parent := d.nodes[first].parent
	second_parent := d.nodes[second].parent
	first_left := d.nodes[first_parent].left == first
	second_left := d.nodes[second_parent].left == second
	if first_left {
		d.nodes[first_parent].left = second
	} else {
		d.nodes[first_parent].right = second
	}
	if second_left {
		d.nodes[second_parent].left = first
	} else {
		d.nodes[second_parent].right = first
	}
	d.nodes[first].parent = second_parent
	d.nodes[second].parent = first_parent
	first_order := d.nodes[first].order
	second_order := d.nodes[second].order
	d.nodes[first].order = second_order
	d.nodes[second].order = first_order
	d.order[first_order] = second
	d.order[second_order] = first
}

func (d *fgkDecoder) update(node int) {
	for node != 0 {
		if d.nodes[node].weight != 0 {
			leader := node
			for order := d.nodes[node].order + 1; order < 510; order++ {
				candidate := d.order[order]
				if d.nodes[candidate].weight != d.nodes[node].weight {
					break
				}
				leader = candidate
			}
			if leader != node && leader != d.nodes[node].parent {
				d.swap(node, leader)
			}
		}
		d.nodes[node].weight++
		node = d.nodes[node].parent
	}
	d.nodes[0].weight++
}

func (d *fgkDecoder) introduce(symbol int) int {
	node := d.zero
	if d.remaining == 1 {
		d.nodes[node].symbol = symbol
		d.leaves[symbol] = node
		d.zero = -1
		d.remaining = 0
		return node
	}
	order := d.nodes[node].order
	next_zero := d.next
	leaf := d.next + 1
	d.next += 2
	d.nodes[next_zero] = fgkNode{
		parent: node,
		left:   -1,
		right:  -1,
		order:  order - 2,
		symbol: -1,
	}
	d.nodes[leaf] = fgkNode{
		parent: node,
		left:   -1,
		right:  -1,
		order:  order - 1,
		symbol: symbol,
	}
	d.nodes[node].left = next_zero
	d.nodes[node].right = leaf
	d.order[order-2] = next_zero
	d.order[order-1] = leaf
	d.leaves[symbol] = leaf
	d.zero = next_zero
	d.remaining--
	return leaf
}

func (d *fgkDecoder) decode(src []byte, size int64) ([]byte, error) {
	if size <= 0 || uint64(size) > uint64(^uint(0)>>1) || (size-1)/8 >= int64(len(src)) {
		return nil, fmt.Errorf("VCDIFF FGK output size: %w", ErrInvalid)
	}
	if d.next == 0 {
		d.nodes[0] = fgkNode{
			parent: -1,
			left:   -1,
			right:  -1,
			order:  510,
			symbol: -1,
		}
		d.next = 1
		d.remaining = 256
	}
	reader := secondaryBits{data: src}
	out := make([]byte, 0, min(int(size), 64<<10))
	for int64(len(out)) < size {
		node := 0
		for d.nodes[node].left != -1 {
			value, err := reader.read(1)
			if err != nil {
				return nil, err
			}
			if value == 0 {
				node = d.nodes[node].left
			} else {
				node = d.nodes[node].right
			}
		}
		if node == d.zero {
			index, err := reader.read(uint(bits.Len(uint(d.remaining - 1))))
			if err != nil {
				return nil, err
			}
			if index >= uint64(d.remaining) {
				return nil, fmt.Errorf("VCDIFF FGK symbol index: %w", ErrInvalid)
			}
			symbol := 0
			for d.leaves[symbol] != 0 || index != 0 {
				if d.leaves[symbol] == 0 {
					index--
				}
				symbol++
			}
			node = d.introduce(symbol)
		}
		out = append(out, byte(d.nodes[node].symbol))
		d.update(node)
	}
	if reader.position != len(src) && (reader.position != len(src)-1 || reader.bit == 0 || src[reader.position]>>reader.bit != 0) {
		return nil, fmt.Errorf("VCDIFF unused FGK input: %w", ErrInvalid)
	}
	return out, nil
}
