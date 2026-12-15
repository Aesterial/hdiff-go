package patch

import (
	"encoding/binary"

	hdiffgo "github.com/aesterial/hdiff-go"
)

type hdCreateWindow struct {
	oldPosition int
	oldLength   int
	newPosition int
	newEnd      int
	covers      []diffMatch
}

func createHDiff(old []byte, new_data []byte, options CreateOptions) ([]byte, error) {
	matches := findMatches(old, new_data)
	if options.Format == HDIFF13 {
		var sections [4][]byte
		var old_end, new_end int
		for _, match := range matches {
			sections[0] = appendPackedSigned(sections[0], int64(match.oldPosition-old_end))
			sections[0] = appendPackedUint(sections[0], uint64(match.newPosition-new_end))
			sections[0] = appendPackedUint(sections[0], uint64(match.length))
			sections[3] = append(sections[3], new_data[new_end:match.newPosition]...)
			old_end = match.oldPosition + match.length
			new_end = match.newPosition + match.length
		}
		sections[3] = append(sections[3], new_data[new_end:]...)
		if len(new_data) != 0 {
			sections[1] = appendPackedTagged(sections[1], uint64(len(new_data)-1), 2, 0)
		}
		header := []byte("HDIFF13&" + options.Compression.String() + "\x00")
		for _, value := range []int{len(new_data), len(old), len(matches)} {
			header = appendPackedUint(header, uint64(value))
		}
		for index, section := range sections {
			compressed, err := compressSection(section, options.Compression)
			if err != nil {
				return nil, err
			}
			header = appendPackedUint(header, uint64(len(section)))
			compressed_size := 0
			if len(compressed) < len(section) {
				compressed_size = len(compressed)
			}
			header = appendPackedUint(header, uint64(compressed_size))
			sections[index] = compressed
		}
		for _, section := range sections {
			header = append(header, section...)
		}
		return header, nil
	}
	window_size := options.WindowSize
	if window_size <= 0 {
		window_size = 1 << 20
	}
	step_limit := min(max(window_size, 64), 64<<10)
	if options.Format == HDIFFSF20 {
		payload, cover_count, max_step := createHDSteps(matches, new_data, 0, step_limit)
		compressed, err := compressSection(payload, options.Compression)
		if err != nil {
			return nil, err
		}
		compressed_size := 0
		if len(compressed) < len(payload) {
			compressed_size = len(compressed)
		}
		header := []byte("HDIFFSF20&" + options.Compression.String() + "\x00")
		for _, value := range []int{len(new_data), len(old), cover_count, max_step, len(payload), compressed_size} {
			header = appendPackedUint(header, uint64(value))
		}
		return append(header, compressed...), nil
	}
	if options.Format != HDIFFW26 {
		return nil, hdiffgo.ErrUnsupported
	}
	checksum_size := options.Checksum.Byte()
	if checksum_size == nil {
		return nil, hdiffgo.ErrUnsupported
	}
	var windows []hdCreateWindow
	match_index := 0
	match_offset := 0
	for new_position := 0; new_position < len(new_data) || len(windows) == 0; {
		window := hdCreateWindow{
			newPosition: new_position,
			newEnd:      new_position + min(window_size, len(new_data)-new_position),
		}
		for match_index < len(matches) {
			match := matches[match_index]
			match.oldPosition += match_offset
			match.newPosition += match_offset
			match.length -= match_offset
			if match.newPosition >= window.newEnd {
				break
			}
			match.length = min(match.length, window.newEnd-match.newPosition)
			old_begin := match.oldPosition
			old_end := match.oldPosition + match.length
			if len(window.covers) != 0 {
				old_begin = min(old_begin, window.oldPosition)
				old_end = max(old_end, window.oldPosition+window.oldLength)
			}
			if old_end-old_begin > window_size {
				window.newEnd = match.newPosition
				break
			}
			window.oldPosition = old_begin
			window.oldLength = old_end - old_begin
			match.newPosition -= new_position
			window.covers = append(window.covers, match)
			match_offset += match.length
			if match_offset == matches[match_index].length {
				match_index++
				match_offset = 0
			}
		}
		windows = append(windows, window)
		new_position = window.newEnd
	}
	var payload []byte
	var max_step, max_sub_covers, max_old_size, cover_count, loaded, last_old_end int
	var old_checksum hdiffgo.Checksum
	if *checksum_size != 0 {
		old_checksum = options.Checksum.New()
	}
	for index, window := range windows {
		for loaded < min(index+2, len(windows)) {
			metadata := windows[loaded]
			payload = appendPackedUint(payload, uint64(metadata.oldLength))
			payload = appendPackedSigned(payload, int64(metadata.oldPosition-last_old_end))
			last_old_end = metadata.oldPosition + metadata.oldLength
			loaded++
		}
		steps, sub_covers, step_size := createHDSteps(window.covers, new_data[window.newPosition:window.newEnd], window.oldPosition, step_limit)
		payload = appendPackedUint(payload, uint64(sub_covers))
		payload = append(payload, steps...)
		max_step = max(max_step, step_size)
		max_sub_covers = max(max_sub_covers, sub_covers)
		max_old_size = max(max_old_size, window.oldLength)
		cover_count += sub_covers
		if old_checksum != nil {
			old_checksum.Append(old[window.oldPosition : window.oldPosition+window.oldLength])
		}
	}
	compressed, err := compressSection(payload, options.Compression)
	if err != nil {
		return nil, err
	}
	compressed_size := 0
	if len(compressed) < len(payload) {
		compressed_size = len(compressed)
	}
	header := append([]byte("HDIFFW26\x00\x00"), options.Compression.String()...)
	header = append(header, '&')
	header = append(header, options.Checksum.String()...)
	header = append(header, 0)
	for _, value := range []int{compressed_size, len(payload), len(new_data), len(old), cover_count, len(windows), 2, max_step, max_sub_covers, max_old_size, int(*checksum_size), 0} {
		header = appendPackedUint(header, uint64(value))
	}
	if *checksum_size != 0 {
		new_checksum := options.Checksum.New()
		new_checksum.Append(new_data)
		header = append(header, old_checksum.Finish()...)
		header = append(header, new_checksum.Finish()...)
		header = append(header, make([]byte, int(*checksum_size))...)
	}
	if len(header) > 4096 {
		return nil, hdiffgo.ErrOutOfBounds
	}
	binary.LittleEndian.PutUint16(header[8:10], uint16(len(header)-10))
	if *checksum_size != 0 {
		diff_checksum := options.Checksum.New()
		diff_checksum.Append(compressed)
		diff_checksum.Append(header[:len(header)-int(*checksum_size)])
		copy(header[len(header)-int(*checksum_size):], diff_checksum.Finish())
	}
	return append(header, compressed...), nil
}

func createHDSteps(matches []diffMatch, new_data []byte, old_base int, step_limit int) ([]byte, int, int) {
	covers := matches
	old_end := old_base
	new_end := 0
	if len(covers) != 0 {
		last := covers[len(covers)-1]
		old_end = last.oldPosition + last.length
		new_end = last.newPosition + last.length
	}
	if new_end < len(new_data) || len(covers) == 0 {
		covers = append(covers, diffMatch{
			oldPosition: old_end,
			newPosition: len(new_data),
		})
	}
	var payload, metadata []byte
	var previous_old, previous_new, literal_position, group_start, covered, max_step int
	flush := func(end int) {
		var rle []byte
		if covered != 0 {
			rle = appendPackedUint(rle, uint64(covered))
		}
		payload = appendPackedUint(payload, uint64(len(metadata)))
		payload = appendPackedUint(payload, uint64(len(rle)))
		payload = append(payload, metadata...)
		payload = append(payload, rle...)
		for _, cover := range covers[group_start:end] {
			payload = append(payload, new_data[literal_position:cover.newPosition]...)
			literal_position = cover.newPosition + cover.length
		}
		max_step = max(max_step, len(metadata)+len(rle))
		metadata = metadata[:0]
		covered = 0
		group_start = end
	}
	for index, cover := range covers {
		var scratch [30]byte
		record := appendPackedSigned(scratch[:0], int64(cover.oldPosition-old_base-previous_old))
		record = appendPackedUint(record, uint64(cover.newPosition-previous_new))
		record = appendPackedUint(record, uint64(cover.length))
		if len(metadata) != 0 && len(metadata)+len(record)+10 > step_limit {
			flush(index)
		}
		metadata = append(metadata, record...)
		covered += cover.length
		previous_old = cover.oldPosition - old_base + cover.length
		previous_new = cover.newPosition + cover.length
	}
	flush(len(covers))
	return payload, len(covers), max_step
}
