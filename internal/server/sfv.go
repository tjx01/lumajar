package server

import (
	"encoding/base64"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"unicode/utf8"
)

type sfvKind int

const (
	sfvBool sfvKind = iota + 1
	sfvInt
	sfvDecimal
	sfvString
	sfvDisplayString
	sfvBytes
	sfvToken
)

type sfvValue struct {
	kind sfvKind
	b    bool
	i    int64
	s    string
	raw  []byte
}

// asString returns the decoded string for both RFC 9651 strings and display strings.
func (v sfvValue) asString() (string, bool) {
	if v.kind == sfvString || v.kind == sfvDisplayString {
		return v.s, true
	}
	return "", false
}

// parseSFVBool parses an RFC 9651 boolean item ("?0" or "?1").
func parseSFVBool(raw string) (bool, error) {
	p := sfvParser{s: raw}
	p.skipOWS()
	v, err := p.parseBool()
	if err != nil {
		return false, err
	}
	p.skipOWS()
	if p.pos != len(p.s) {
		return false, errors.New("unexpected trailing characters in boolean")
	}
	return v.b, nil
}

// parseSFVDictionary parses an RFC 9651 dictionary from joined header values.
func parseSFVDictionary(raw string) (map[string]sfvValue, error) {
	out := make(map[string]sfvValue)
	p := sfvParser{s: raw}
	p.skipOWS()
	if p.pos == len(p.s) {
		return out, nil
	}
	for {
		key, err := p.parseKey()
		if err != nil {
			return nil, err
		}
		var val sfvValue
		if p.pos < len(p.s) && p.s[p.pos] == '=' {
			p.pos++
			val, err = p.parseMemberValue()
			if err != nil {
				return nil, fmt.Errorf("invalid value for key %q: %w", key, err)
			}
		} else {
			val = sfvValue{kind: sfvBool, b: true}
		}
		if err := p.skipParameters(); err != nil {
			return nil, fmt.Errorf("invalid parameters for key %q: %w", key, err)
		}
		out[key] = val

		p.skipOWS()
		if p.pos == len(p.s) {
			return out, nil
		}
		if p.s[p.pos] != ',' {
			return nil, fmt.Errorf("expected ',' at offset %d", p.pos)
		}
		p.pos++
		p.skipOWS()
		if p.pos == len(p.s) {
			return nil, errors.New("trailing ',' in dictionary")
		}
	}
}

type sfvParser struct {
	s   string
	pos int
}

func (p *sfvParser) skipOWS() {
	for p.pos < len(p.s) && (p.s[p.pos] == ' ' || p.s[p.pos] == '\t') {
		p.pos++
	}
}

func (p *sfvParser) parseKey() (string, error) {
	if p.pos >= len(p.s) {
		return "", errors.New("unexpected end of input while parsing key")
	}
	c := p.s[p.pos]
	if !isSFVLcalpha(c) && c != '*' {
		return "", fmt.Errorf("invalid key start %q", c)
	}
	start := p.pos
	p.pos++
	for p.pos < len(p.s) {
		c = p.s[p.pos]
		if isSFVLcalpha(c) || isDigit(c) || c == '_' || c == '-' || c == '.' || c == '*' {
			p.pos++
			continue
		}
		break
	}
	return p.s[start:p.pos], nil
}

func (p *sfvParser) parseMemberValue() (sfvValue, error) {
	if p.pos >= len(p.s) {
		return sfvValue{}, errors.New("unexpected end of input while parsing value")
	}
	c := p.s[p.pos]
	switch {
	case c == '?':
		return p.parseBool()
	case c == '"':
		return p.parseString()
	case c == '%':
		return p.parseDisplayString()
	case c == ':':
		return p.parseByteSequence()
	case c == '-' || isDigit(c):
		return p.parseNumber()
	case isSFVTokenStart(c):
		return p.parseToken()
	default:
		return sfvValue{}, fmt.Errorf("unsupported value prefix %q", c)
	}
}

func (p *sfvParser) skipParameters() error {
	for p.pos < len(p.s) && p.s[p.pos] == ';' {
		p.pos++
		p.skipOWS()
		if _, err := p.parseKey(); err != nil {
			return err
		}
		if p.pos < len(p.s) && p.s[p.pos] == '=' {
			p.pos++
			if _, err := p.parseMemberValue(); err != nil {
				return err
			}
		}
	}
	return nil
}

func (p *sfvParser) parseBool() (sfvValue, error) {
	if p.pos+2 > len(p.s) || p.s[p.pos] != '?' {
		return sfvValue{}, errors.New("invalid boolean")
	}
	switch p.s[p.pos+1] {
	case '0':
		p.pos += 2
		return sfvValue{kind: sfvBool, b: false}, nil
	case '1':
		p.pos += 2
		return sfvValue{kind: sfvBool, b: true}, nil
	default:
		return sfvValue{}, errors.New("invalid boolean value")
	}
}

func (p *sfvParser) parseString() (sfvValue, error) {
	p.pos++ // skip opening '"'
	var b strings.Builder
	for p.pos < len(p.s) {
		c := p.s[p.pos]
		p.pos++
		if c == '\\' {
			if p.pos >= len(p.s) {
				return sfvValue{}, errors.New("incomplete escape in string")
			}
			esc := p.s[p.pos]
			p.pos++
			if esc != '"' && esc != '\\' {
				return sfvValue{}, fmt.Errorf("invalid escape \\%c in string", esc)
			}
			b.WriteByte(esc)
			continue
		}
		if c == '"' {
			return sfvValue{kind: sfvString, s: b.String()}, nil
		}
		if c < 0x20 || c > 0x7e {
			return sfvValue{}, fmt.Errorf("invalid byte 0x%02x in string", c)
		}
		b.WriteByte(c)
	}
	return sfvValue{}, errors.New("unterminated string")
}

// parseDisplayString parses RFC 9651 Section 3.3.8 Display Strings (%"..." with lowercase %xx UTF-8 escapes).
func (p *sfvParser) parseDisplayString() (sfvValue, error) {
	if p.pos+2 > len(p.s) || p.s[p.pos] != '%' || p.s[p.pos+1] != '"' {
		return sfvValue{}, errors.New("display string must start with %\"")
	}
	p.pos += 2
	var buf []byte
	for p.pos < len(p.s) {
		c := p.s[p.pos]
		p.pos++
		if c == '"' {
			if !utf8.Valid(buf) {
				return sfvValue{}, errors.New("display string is not valid UTF-8")
			}
			return sfvValue{kind: sfvDisplayString, s: string(buf)}, nil
		}
		if c == '%' {
			if p.pos+2 > len(p.s) {
				return sfvValue{}, errors.New("incomplete percent-encoding in display string")
			}
			hi, ok1 := lowerHexVal(p.s[p.pos])
			lo, ok2 := lowerHexVal(p.s[p.pos+1])
			if !ok1 || !ok2 {
				return sfvValue{}, errors.New("percent-encoding in display string must use lowercase hex")
			}
			p.pos += 2
			buf = append(buf, (hi<<4)|lo)
			continue
		}
		if c < 0x20 || c > 0x7e {
			return sfvValue{}, fmt.Errorf("invalid byte 0x%02x in display string", c)
		}
		buf = append(buf, c)
	}
	return sfvValue{}, errors.New("unterminated display string")
}

func (p *sfvParser) parseByteSequence() (sfvValue, error) {
	p.pos++ // skip opening ':'
	start := p.pos
	for p.pos < len(p.s) && p.s[p.pos] != ':' {
		c := p.s[p.pos]
		if !isBase64Char(c) {
			return sfvValue{}, fmt.Errorf("invalid byte sequence char %q", c)
		}
		p.pos++
	}
	if p.pos >= len(p.s) {
		return sfvValue{}, errors.New("unterminated byte sequence")
	}
	encoded := p.s[start:p.pos]
	p.pos++ // skip closing ':'
	decoded, err := base64.StdEncoding.DecodeString(encoded)
	if err != nil {
		return sfvValue{}, fmt.Errorf("invalid base64 in byte sequence: %w", err)
	}
	return sfvValue{kind: sfvBytes, raw: decoded}, nil
}

func (p *sfvParser) parseNumber() (sfvValue, error) {
	start := p.pos
	if p.s[p.pos] == '-' {
		p.pos++
	}
	intStart := p.pos
	for p.pos < len(p.s) && isDigit(p.s[p.pos]) {
		p.pos++
	}
	intDigits := p.pos - intStart
	if intDigits == 0 {
		return sfvValue{}, errors.New("invalid number")
	}
	if p.pos < len(p.s) && p.s[p.pos] == '.' {
		if intDigits > 12 {
			return sfvValue{}, errors.New("decimal integer part too long")
		}
		p.pos++
		fracStart := p.pos
		for p.pos < len(p.s) && isDigit(p.s[p.pos]) {
			p.pos++
		}
		fracDigits := p.pos - fracStart
		if fracDigits == 0 || fracDigits > 3 {
			return sfvValue{}, errors.New("invalid decimal fractional digits")
		}
		return sfvValue{kind: sfvDecimal, s: p.s[start:p.pos]}, nil
	}
	if intDigits > 15 {
		return sfvValue{}, errors.New("integer too long")
	}
	n, err := strconv.ParseInt(p.s[start:p.pos], 10, 64)
	if err != nil {
		return sfvValue{}, errors.New("integer out of range")
	}
	return sfvValue{kind: sfvInt, i: n}, nil
}

func (p *sfvParser) parseToken() (sfvValue, error) {
	start := p.pos
	p.pos++
	for p.pos < len(p.s) && isSFVTokenChar(p.s[p.pos]) {
		p.pos++
	}
	return sfvValue{kind: sfvToken, s: p.s[start:p.pos]}, nil
}

func isSFVLcalpha(c byte) bool {
	return c >= 'a' && c <= 'z'
}

func isAlpha(c byte) bool {
	return (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z')
}

func isDigit(c byte) bool {
	return c >= '0' && c <= '9'
}

func lowerHexVal(c byte) (byte, bool) {
	switch {
	case c >= '0' && c <= '9':
		return c - '0', true
	case c >= 'a' && c <= 'f':
		return c - 'a' + 10, true
	default:
		return 0, false
	}
}

func isBase64Char(c byte) bool {
	return isAlpha(c) || isDigit(c) || c == '+' || c == '/' || c == '='
}

func isSFVTokenStart(c byte) bool {
	return isAlpha(c) || c == '*'
}

func isSFVTokenChar(c byte) bool {
	if isAlpha(c) || isDigit(c) {
		return true
	}
	switch c {
	case '!', '#', '$', '%', '&', '\'', '*', '+', '-', '.', '^', '_', '`', '|', '~', ':', '/':
		return true
	default:
		return false
	}
}
