package stock

import (
	"bufio"
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"unicode/utf8"

	"github.com/umpty/layerdust/internal/engine"
)

const (
	jsonFile    = "json-file"
	localFile   = "local"
	stdout      = "stdout"
	headerSize  = 8
	lengthField = 4
	frameLimit  = 16 << 20
	readAtOnce  = 64 << 10
	nameLimit   = 64
)

var errFrame = errors.New("the log is not in the form that was announced")

// readLog finds out what the log of a container takes. A daemon on the same machine lets the files be looked at, when
// the user may. Any other sends the log, of which at most limit bytes are read.
func readLog(ctx context.Context, daemon *engine.Daemon, id string, container *engine.Container, limit int64) Log {
	settings := container.HostConfig.LogConfig
	log := Log{Driver: settings.Type, Limited: settings.Config["max-size"] != "" || settings.Type == localFile}

	switch settings.Type {
	case jsonFile, localFile:
	case "none":
		log.Limited = true

		return log
	default:
		log.Limited = true
		log.Unread = "kept by the log driver " + settings.Type

		return log
	}

	if size, found := logFiles(id, container.LogPath); found {
		log.Size = size

		return log
	}

	size, partial, err := countLog(ctx, daemon, id, container, limit)
	log.Size, log.Partial = size, partial

	if err != nil {
		log.Size, log.Partial = 0, false
		log.Unread = "the daemon does not give its log"
	}

	return log
}

// logFiles adds up the files of a log. The path holds the ID of the container, so a file that is there is the right one.
func logFiles(id, path string) (int64, bool) {
	if len(id) != nameLimit || !filepath.IsAbs(path) || !strings.HasPrefix(filepath.Base(path), id) {
		return 0, false
	}

	entries, err := os.ReadDir(filepath.Dir(path))
	if err != nil {
		return 0, false
	}

	total, found := int64(0), false

	for _, entry := range entries {
		if !strings.HasPrefix(entry.Name(), filepath.Base(path)) {
			continue
		}

		info, err := entry.Info()
		if err != nil {
			return 0, false
		}

		total += info.Size()
		found = true
	}

	return total, found
}

func countLog(
	ctx context.Context, daemon *engine.Daemon, id string, container *engine.Container, limit int64,
) (size int64, partial bool, err error) {
	stream, err := daemon.Log(ctx, id)
	if err != nil {
		return 0, false, fmt.Errorf("size of a log: %w", err)
	}

	// The rest of a log that is too long is not read, so ending it early is no fault.
	defer stream.Close() //nolint:errcheck // see above

	counted := &io.LimitedReader{R: stream, N: limit}
	reader := bufio.NewReaderSize(counted, readAtOnce)
	next := nextFrame

	if container.Config.Tty {
		next = nextLine
	}

	for {
		one, err := next(reader)
		if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
			return size, counted.N <= 0, nil
		}

		if err != nil {
			return 0, false, err
		}

		size += one.stored(container.HostConfig.LogConfig.Type)
	}
}

// message is one entry of a log. It arrives as a time, a space and the text.
type message struct {
	stream string
	text   []byte
}

// nextFrame reads one message, which starts with its stream and its length.
func nextFrame(reader *bufio.Reader) (message, error) {
	var header [headerSize]byte
	if _, err := io.ReadFull(reader, header[:]); err != nil {
		return message{}, fmt.Errorf("read a log: %w", err)
	}

	streams := []string{stdout, stdout, "stderr"}

	length := binary.BigEndian.Uint32(header[lengthField:])
	if length > frameLimit || int(header[0]) >= len(streams) {
		return message{}, errFrame
	}

	text := make([]byte, length)
	if _, err := io.ReadFull(reader, text); err != nil {
		return message{}, fmt.Errorf("read a log: %w", err)
	}

	return message{streams[header[0]], text}, nil
}

func nextLine(reader *bufio.Reader) (message, error) {
	line, err := reader.ReadBytes('\n')
	if len(line) == 0 && err != nil {
		return message{}, fmt.Errorf("read a log: %w", err)
	}

	return message{stdout, line}, nil
}

// stored is what the message takes in the file.
func (m message) stored(driver string) int64 {
	moment, text, found := bytes.Cut(m.text, []byte(" "))
	if !found {
		moment, text = nil, m.text
	}

	if driver == localFile {
		// Two lengths, and the fields with their numbers and lengths around the text and the time.
		const around = 27

		return int64(len(text)) + around
	}

	// The daemon sends a time with all its digits, and stores it without the zeros at the end.
	moment = append(bytes.TrimRight(bytes.TrimSuffix(moment, []byte("Z")), "0"), 'Z')
	frame := len(`{"log":"","stream":"","time":""}`) + 1

	return int64(frame + len(m.stream) + len(moment) + escaped(text))
}

// escaped is the length of a text inside JSON the way the daemon writes it.
func escaped(text []byte) int {
	const pair, code = 2, 6

	length := 0

	for len(text) > 0 {
		letter, width := utf8.DecodeRune(text)
		text = text[width:]

		switch {
		case strings.ContainsRune("\"\\\n\r", letter):
			length += pair
		case letter < ' ', strings.ContainsRune("<>&\u2028\u2029", letter), letter == utf8.RuneError && width == 1:
			length += code
		default:
			length += width
		}
	}

	return length
}
