package main

import (
	"bufio"
	"bytes"
	"encoding/binary"
	"io"
	"os"
	"strings"
)

const maxJPEGMetadataBytes = 8 * 1024 * 1024

func isJPEGExtension(extension string) bool {
	switch strings.ToLower(extension) {
	case ".jpg", ".jpeg", ".jpe", ".jfif":
		return true
	default:
		return false
	}
}

// readJPEGOrientation 读取 JPEG APP1 中的 EXIF Orientation，缺失或非法时按 1 处理。
func readJPEGOrientation(path string) int {
	handle, err := os.Open(path)
	if err != nil {
		return 1
	}
	defer handle.Close()
	reader := bufio.NewReader(handle)

	var signature [2]byte
	if _, err := io.ReadFull(reader, signature[:]); err != nil || signature[0] != 0xFF || signature[1] != 0xD8 {
		return 1
	}
	scanned := 2
	for scanned < maxJPEGMetadataBytes {
		value, err := reader.ReadByte()
		if err != nil {
			return 1
		}
		if value != 0xFF {
			continue
		}
		marker, err := reader.ReadByte()
		if err != nil {
			return 1
		}
		for marker == 0xFF {
			marker, err = reader.ReadByte()
			if err != nil {
				return 1
			}
		}
		scanned += 2

		if marker == 0xD9 || marker == 0xDA {
			return 1
		}
		if marker == 0x01 || (marker >= 0xD0 && marker <= 0xD7) {
			continue
		}

		var lengthBytes [2]byte
		if _, err := io.ReadFull(reader, lengthBytes[:]); err != nil {
			return 1
		}
		segmentLength := int(binary.BigEndian.Uint16(lengthBytes[:]))
		if segmentLength < 2 {
			return 1
		}
		payloadLength := segmentLength - 2
		scanned += 2 + payloadLength

		if marker == 0xE1 && payloadLength >= 14 && payloadLength <= 1024*1024 {
			payload := make([]byte, payloadLength)
			if _, err := io.ReadFull(reader, payload); err != nil {
				return 1
			}
			if bytes.HasPrefix(payload, []byte{'E', 'x', 'i', 'f', 0, 0}) {
				if orientation := parseExifOrientation(payload[6:]); orientation >= 1 && orientation <= 8 {
					return orientation
				}
			}
			continue
		}

		if _, err := io.CopyN(io.Discard, reader, int64(payloadLength)); err != nil {
			return 1
		}
	}
	return 1
}

func parseExifOrientation(tiff []byte) int {
	if len(tiff) < 8 {
		return 1
	}
	var order binary.ByteOrder
	switch string(tiff[:2]) {
	case "II":
		order = binary.LittleEndian
	case "MM":
		order = binary.BigEndian
	default:
		return 1
	}
	if order.Uint16(tiff[2:4]) != 42 {
		return 1
	}
	ifdOffset := int(order.Uint32(tiff[4:8]))
	if ifdOffset < 0 || ifdOffset+2 > len(tiff) {
		return 1
	}
	entryCount := int(order.Uint16(tiff[ifdOffset : ifdOffset+2]))
	position := ifdOffset + 2
	for index := 0; index < entryCount && position+12 <= len(tiff); index++ {
		tag := order.Uint16(tiff[position : position+2])
		dataType := order.Uint16(tiff[position+2 : position+4])
		count := order.Uint32(tiff[position+4 : position+8])
		if tag == 0x0112 && dataType == 3 && count >= 1 {
			orientation := int(order.Uint16(tiff[position+8 : position+10]))
			if orientation >= 1 && orientation <= 8 {
				return orientation
			}
			return 1
		}
		position += 12
	}
	return 1
}
