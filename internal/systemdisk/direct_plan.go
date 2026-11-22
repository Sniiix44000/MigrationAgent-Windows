package systemdisk

import (
	"bufio"
	"context"
	"encoding/binary"
	"fmt"
	"hash/crc32"
	"io"
	"os"
)

// directPlan stages only the sectors that still need to be written.
type directPlan struct {
	file    *os.File
	output  *bufio.Writer
	records int64
}

func (p *directPlan) add(offset int64, data []byte) error {
	if p.file == nil {
		file, err := os.CreateTemp("", "migrationagent-sectors-*")
		if err != nil {
			return err
		}
		p.file = file
		p.output = bufio.NewWriterSize(file, 1<<20)
	}
	var record [16]byte
	binary.LittleEndian.PutUint64(record[:8], uint64(offset))
	binary.LittleEndian.PutUint32(record[8:12], uint32(len(data)))
	binary.LittleEndian.PutUint32(record[12:], directRecordCRC(record[:12], data))
	if _, err := p.output.Write(record[:]); err != nil {
		return err
	}
	if _, err := p.output.Write(data); err != nil {
		return err
	}
	p.records++
	return nil
}

func (p *directPlan) apply(ctx context.Context, target io.WriterAt, buffer []byte) (int64, error) {
	if p.file == nil {
		return 0, nil
	}
	if err := p.output.Flush(); err != nil {
		return 0, err
	}
	if _, err := p.file.Seek(0, io.SeekStart); err != nil {
		return 0, err
	}
	input := bufio.NewReaderSize(p.file, 1<<20)
	var written int64
	var record [16]byte
	for range p.records {
		if err := ctx.Err(); err != nil {
			return written, err
		}
		if _, err := io.ReadFull(input, record[:]); err != nil {
			return written, err
		}
		size := binary.LittleEndian.Uint32(record[8:12])
		if size == 0 || uint64(size) > uint64(len(buffer)) {
			return written, fmt.Errorf("invalid staged sector range size: %d", size)
		}
		data := buffer[:size]
		if _, err := io.ReadFull(input, data); err != nil {
			return written, err
		}
		if directRecordCRC(record[:12], data) != binary.LittleEndian.Uint32(record[12:]) {
			return written, fmt.Errorf("staged sector range checksum mismatch")
		}
		offset := int64(binary.LittleEndian.Uint64(record[:8]))
		n, err := target.WriteAt(data, offset)
		written += int64(n)
		if err != nil {
			return written, err
		}
		if n != len(data) {
			return written, io.ErrShortWrite
		}
	}
	return written, nil
}

func (p *directPlan) close() {
	if p.file != nil {
		p.file.Close()
		os.Remove(p.file.Name())
	}
}

func directRecordCRC(header, data []byte) uint32 {
	return crc32.Update(crc32.ChecksumIEEE(header), crc32.IEEETable, data)
}
