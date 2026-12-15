package patch

import (
	"bytes"
	"encoding/binary"

	"github.com/dsnet/compress/bzip2"
)

func createBSDiff(old []byte, new_data []byte, options CreateOptions) ([]byte, error) {
	matches := findMatches(old, new_data)
	var sections [3][]byte
	endsley := options.Format == BSDIFF43
	diff_index, extra_index := 1, 2
	if endsley {
		diff_index, extra_index = 0, 0
	}
	old_pos, new_pos := 0, 0
	index := 0
	for new_pos < len(new_data) {
		diff_end := new_pos
		if len(matches) == 0 {
			diff_end = min(len(old), len(new_data))
		} else {
			for index < len(matches) && matches[index].oldPosition-old_pos == matches[index].newPosition-new_pos {
				diff_end = matches[index].newPosition + matches[index].length
				index++
			}
		}
		length := diff_end - new_pos
		next_old := old_pos + length
		next_new := len(new_data)
		if index < len(matches) {
			next_old = matches[index].oldPosition
			next_new = matches[index].newPosition
		}
		seek := next_old - old_pos - length
		offset := uint64(seek)
		if seek < 0 {
			offset = uint64(-seek) | 1<<63
		}
		sections[0] = binary.LittleEndian.AppendUint64(sections[0], uint64(length))
		sections[0] = binary.LittleEndian.AppendUint64(sections[0], uint64(next_new-diff_end))
		sections[0] = binary.LittleEndian.AppendUint64(sections[0], offset)
		start := len(sections[diff_index])
		sections[diff_index] = append(sections[diff_index], make([]byte, length)...)
		delta := sections[diff_index][start:]
		for i := range delta {
			delta[i] = new_data[new_pos+i] - old[old_pos+i]
		}
		sections[extra_index] = append(sections[extra_index], new_data[diff_end:next_new]...)
		new_pos, old_pos = next_new, next_old
	}
	var out bytes.Buffer
	if endsley {
		out.WriteString(string(BSDIFF43))
		out.Write(binary.LittleEndian.AppendUint64(nil, uint64(len(new_data))))
		if options.Raw {
			out.Write(sections[0])
			return out.Bytes(), nil
		}
	} else {
		out.WriteString(string(BSDIFF40))
		out.Write(make([]byte, 24))
		binary.LittleEndian.PutUint64(out.Bytes()[24:], uint64(len(new_data)))
	}
	writer, err := bzip2.NewWriter(&out, &bzip2.WriterConfig{Level: min(9, len(new_data)/100000+1)})
	if err != nil {
		return nil, err
	}
	for i, data := range sections {
		if i > 0 {
			if err = writer.Reset(&out); err != nil {
				return nil, err
			}
		}
		start := out.Len()
		if err = writeFull(writer, data); err != nil {
			return nil, err
		}
		if err = writer.Close(); err != nil {
			return nil, err
		}
		if endsley {
			break
		}
		if i < 2 {
			binary.LittleEndian.PutUint64(out.Bytes()[8+i*8:], uint64(out.Len()-start))
		}
	}
	return out.Bytes(), nil
}
