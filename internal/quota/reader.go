package quota

import (
	"bufio"
	"bytes"
	"errors"
	"io"
)

// ReadSamplesBounded parses JSONL sample lines from r while bounding
// memory per line to maxLineBytes. Any line longer than maxLineBytes (excluding
// trailing line endings) is drained and counted in Skipped.MalformedLines.
func ReadSamplesBounded(r io.Reader, maxLineBytes int) ([]Sample, Skipped, error) {
	if maxLineBytes <= 0 {
		maxLineBytes = MaxSampleLineBytes
	}
	br := bufio.NewReaderSize(r, 64*1024)
	var samples []Sample
	var skipped Skipped

	for {
		line, tooLong, err := readBoundedLine(br, maxLineBytes)
		if err != nil && !errors.Is(err, io.EOF) {
			return nil, skipped, err
		}
		if tooLong {
			skipped.MalformedLines++
		} else {
			trimmed := bytes.TrimSpace(line)
			if len(trimmed) > 0 {
				s, parseErr := ParseSampleLine(trimmed)
				if parseErr != nil {
					skipped.MalformedLines++
				} else {
					samples = append(samples, s)
				}
			}
		}
		if errors.Is(err, io.EOF) {
			break
		}
	}
	return samples, skipped, nil
}

func readBoundedLine(br *bufio.Reader, maxBytes int) ([]byte, bool, error) {
	var buf []byte
	tooLong := false
	for {
		chunk, err := br.ReadSlice('\n')
		if err == nil {
			chunk = chunk[:len(chunk)-1]
			if !tooLong {
				if len(buf)+len(chunk) > maxBytes+1 {
					tooLong = true
					buf = nil
				} else {
					buf = append(buf, chunk...)
					if len(buf) > 0 && buf[len(buf)-1] == '\r' {
						buf = buf[:len(buf)-1]
					}
					if len(buf) > maxBytes {
						tooLong = true
						buf = nil
					}
				}
			}
			return buf, tooLong, nil
		}
		if errors.Is(err, bufio.ErrBufferFull) {
			if !tooLong {
				if len(buf)+len(chunk) > maxBytes+1 {
					tooLong = true
					buf = nil
				} else {
					buf = append(buf, chunk...)
				}
			}
			continue
		}
		if errors.Is(err, io.EOF) {
			if !tooLong {
				if len(buf)+len(chunk) > maxBytes+1 {
					tooLong = true
					buf = nil
				} else {
					buf = append(buf, chunk...)
					if len(buf) > 0 && buf[len(buf)-1] == '\r' {
						buf = buf[:len(buf)-1]
					}
					if len(buf) > maxBytes {
						tooLong = true
						buf = nil
					}
				}
			}
			return buf, tooLong, io.EOF
		}
		return nil, false, err
	}
}
