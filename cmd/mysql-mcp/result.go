package main

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/ai-acexy/mcp-mysql/internal/config"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// Consume the driver buffer in Scan before database/sql copies a large field.
// The byte slice is valid only during this callback.
type resultCell struct {
	value     *any
	remaining *int
}

func (c resultCell) Scan(src any) error {
	if *c.remaining < 0 {
		return nil
	}
	switch x := src.(type) {
	case []byte:
		*c.remaining -= len(x) + 2
		if *c.remaining < 0 {
			return nil
		}
		if utf8.Valid(x) {
			// Account for JSON escaping before copying or encoding a large field.
			for i, b := range x {
				switch b {
				case '"', '\\', '\b', '\f', '\n', '\r', '\t':
					*c.remaining--
				case '<', '>', '&':
					*c.remaining -= 5
				default:
					if b < 0x20 {
						*c.remaining -= 5
					} else if b == 0xe2 && i+2 < len(x) && x[i+1] == 0x80 && (x[i+2] == 0xa8 || x[i+2] == 0xa9) {
						*c.remaining -= 3
					}
				}
				if *c.remaining < 0 {
					return nil
				}
			}
			*c.value = string(x)
		} else {
			*c.remaining -= base64.StdEncoding.EncodedLen(len(x)) + 11 - len(x)
			if *c.remaining >= 0 {
				*c.value = map[string]string{"base64": base64.StdEncoding.EncodeToString(x)}
			}
		}
	case int64:
		*c.value = strconv.FormatInt(x, 10)
	case uint64:
		*c.value = strconv.FormatUint(x, 10)
	default:
		*c.value = src
	}
	return nil
}

// 为 JSON-RPC 外层、请求 ID 和 SSE 字段预留空间。内层 JSON 已转义控制字符和 HTML。
const maxEncodedText = min(mcp.DefaultMaxLineLength, mcp.DefaultMaxEventSize) - (4 << 10)

func textSize(data []byte) int {
	return len(data) + bytes.Count(data, []byte{'"'}) + bytes.Count(data, []byte{'\\'})
}

// 直接接收 Encoder 的输出，避免 Marshal 为每行再复制一份 JSON。
type rowWriter struct {
	buf       *strings.Builder
	remaining int
	wireLeft  int
	checkWire bool
	comma     bool
}

func (w *rowWriter) Write(data []byte) (int, error) {
	row := bytes.TrimSuffix(data, []byte{'\n'})
	w.remaining -= len(row)
	if w.checkWire {
		w.wireLeft -= textSize(row)
	}
	if w.remaining < 0 || w.wireLeft < 0 {
		return 0, errRowTooLarge
	}
	if w.comma {
		w.buf.WriteByte(',')
		w.comma = false
	}
	w.buf.Write(row)
	return len(data), nil
}

var errRowTooLarge = errors.New("row exceeds result budget")

func readQuery(ctx context.Context, conn *sql.Conn, wire *wireHandle, p config.Profile, statement string, values []any) (string, error) {
	queryCtx, stop := context.WithCancel(ctx)
	defer stop()
	rows, err := conn.QueryContext(queryCtx, statement, values...)
	if err != nil {
		if ctx.Err() != nil {
			err = ctx.Err()
		}
		d := databaseError("query", err)
		if d.transientConnection() {
			discard(conn)
		}
		return "", d
	}
	complete := false
	defer func() {
		if !complete {
			wire.abort()
			stop()
		}
		rows.Close()
		if !complete {
			discard(conn)
		}
	}()
	columns, err := rows.Columns()
	if err != nil {
		return "", databaseError("result metadata", err)
	}

	header, err := json.Marshal(columns)
	const prefix = `{"columns":`
	const middle = `,"rows":[`
	const tail = `],"truncated":false}`
	writer := rowWriter{checkWire: p.MaxBytes > maxEncodedText/2, wireLeft: maxEncodedText}
	// 小结果即使每个字节都需要二次转义也不会超限。
	if writer.checkWire {
		writer.wireLeft = maxEncodedText - textSize([]byte(prefix+middle+tail)) - textSize(header)
		if writer.wireLeft < 0 {
			return "", resultError("Column metadata exceeds the transport budget.")
		}
	}
	if err != nil || len(header)+len(prefix)+len(middle)+len(tail) > p.MaxBytes {
		return "", resultError("Column metadata exceeds the result budget.")
	}
	// 直接构建 MCP 文本，避免返回前再复制整份 JSON。
	var buf strings.Builder
	buf.Grow(len(prefix) + len(header) + len(middle) + len(tail))
	buf.WriteString(prefix)
	buf.Write(header)
	buf.WriteString(middle)
	truncated := func() (string, error) {
		buf.WriteString(`],"truncated":true}`)
		return buf.String(), nil
	}
	data := make([]any, len(columns))
	ptr := make([]any, len(columns))
	var budget int
	for i := range data {
		ptr[i] = resultCell{&data[i], &budget}
	}
	writer.buf = &buf
	encoder := json.NewEncoder(&writer)
	count := 0
	for rows.Next() {
		if count >= p.MaxRows {
			return truncated()
		}
		writer.remaining = p.MaxBytes - buf.Len() - len(tail)
		writer.comma = count > 0
		if writer.comma {
			writer.remaining--
			writer.wireLeft--
		}
		budget = min(writer.remaining, writer.wireLeft) - 1 - len(columns)
		if err := rows.Scan(ptr...); err != nil {
			return "", databaseError("scan row", err)
		}
		if budget < 0 {
			return truncated()
		}
		start := buf.Len()
		if err := encoder.Encode(data); err != nil {
			if err == errRowTooLarge {
				if buf.Len() == start {
					return truncated()
				}
				return buf.String()[:start] + `],"truncated":true}`, nil
			}
			return "", resultError("Cannot encode the result row.")
		}
		count++
	}
	if err := rows.Err(); err != nil {
		if ctx.Err() != nil {
			err = ctx.Err()
		}
		return "", databaseError("read result", err)
	}
	complete = true
	buf.WriteString(tail)
	return buf.String(), nil
}
