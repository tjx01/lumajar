package e2e

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

// OpenAPIValidator performs lightweight response validation against Immich's upstream OpenAPI 3.1 spec.
type OpenAPIValidator struct {
	paths   map[string]map[string]openAPIOperation
	schemas map[string]*openAPISchema
}

type openAPISpec struct {
	Paths      map[string]map[string]openAPIOperation `json:"paths"`
	Components struct {
		Schemas map[string]*openAPISchema `json:"schemas"`
	} `json:"components"`
}

type openAPIOperation struct {
	Responses map[string]openAPIResponse `json:"responses"`
}

type openAPIResponse struct {
	Content map[string]openAPIMediaType `json:"content"`
}

type openAPIMediaType struct {
	Schema *openAPISchema `json:"schema"`
}

type openAPISchema struct {
	Ref                  string                    `json:"$ref"`
	Type                 openAPIType               `json:"type"`
	Required             []string                  `json:"required"`
	Properties           map[string]*openAPISchema `json:"properties"`
	Items                *openAPISchema            `json:"items"`
	Enum                 []any                     `json:"enum"`
	AnyOf                []*openAPISchema           `json:"anyOf"`
	AdditionalProperties json.RawMessage           `json:"additionalProperties"`
}

type openAPIType []string

func (t *openAPIType) UnmarshalJSON(data []byte) error {
	trimmed := bytes.TrimSpace(data)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		*t = nil
		return nil
	}
	if trimmed[0] == '"' {
		var single string
		if err := json.Unmarshal(trimmed, &single); err != nil {
			return err
		}
		*t = []string{single}
		return nil
	}
	var multi []string
	if err := json.Unmarshal(trimmed, &multi); err != nil {
		return err
	}
	*t = multi
	return nil
}

// LoadDefaultOpenAPIValidator loads docs/upstream/immich-openapi-specs.json from LUMAJAR_OPENAPI_SPEC or relative to the repo root.
// If LUMAJAR_OPENAPI_SPEC is explicitly set, failure to load it is returned directly.
// Otherwise, a missing default spec wraps os.ErrNotExist so open-source checkouts without the upstream JSON can run functional tests.
func LoadDefaultOpenAPIValidator() (*OpenAPIValidator, error) {
	if envPath := strings.TrimSpace(os.Getenv("LUMAJAR_OPENAPI_SPEC")); envPath != "" {
		return LoadOpenAPIValidator(envPath)
	}
	candidates := []string{
		filepath.Join("..", "docs", "upstream", "immich-openapi-specs.json"),
		filepath.Join("docs", "upstream", "immich-openapi-specs.json"),
	}
	for _, p := range candidates {
		if _, err := os.Stat(p); err == nil {
			return LoadOpenAPIValidator(p)
		}
	}
	return nil, fmt.Errorf("immich-openapi-specs.json not found in %v: %w", candidates, os.ErrNotExist)
}

func LoadOpenAPIValidator(path string) (*OpenAPIValidator, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read OpenAPI spec %s: %w", path, err)
	}
	var spec openAPISpec
	if err := json.Unmarshal(raw, &spec); err != nil {
		return nil, fmt.Errorf("parse OpenAPI spec %s: %w", path, err)
	}
	return &OpenAPIValidator{
		paths:   spec.Paths,
		schemas: spec.Components.Schemas,
	}, nil
}

// ValidateResponse checks status code, JSON schema, and Sync v2 JSONL events against the OpenAPI spec.
// Non-OpenAPI LumaJar routes (GET /.well-known/immich and /api/admin/*) are exempted.
func (v *OpenAPIValidator) ValidateResponse(method, rawPath string, statusCode int, contentType string, body []byte) error {
	if v == nil {
		return nil
	}
	path := rawPath
	if idx := strings.IndexByte(path, '?'); idx >= 0 {
		path = path[:idx]
	}
	if method == http.MethodGet && path == "/.well-known/immich" {
		return nil
	}
	if strings.HasPrefix(path, "/api/admin/") || path == "/api/admin" {
		return nil
	}
	// Error responses (4xx/5xx) are validated by status/error assertions in individual tests.
	if statusCode >= 400 {
		return nil
	}

	specPath := strings.TrimPrefix(path, "/api")
	if specPath == "" {
		specPath = "/"
	}
	m := strings.ToLower(method)

	op, matchedPath, ok := v.matchOperation(m, specPath)
	if !ok {
		return fmt.Errorf("openapi: operation %s %s not found in spec", method, specPath)
	}

	if m == "post" && matchedPath == "/sync/stream" && statusCode == http.StatusOK {
		return v.validateSyncStream(body)
	}

	codeStr := strconv.Itoa(statusCode)
	respSpec, ok := op.Responses[codeStr]
	if !ok {
		// Immich's OpenAPI spec omits 206 Partial Content for HTTP Range streaming endpoints.
		if statusCode == http.StatusPartialContent {
			if okResp, has200 := op.Responses["200"]; has200 {
				if _, isBinary := okResp.Content["application/octet-stream"]; isBinary {
					return nil
				}
			}
		}
		return fmt.Errorf("openapi: %s %s (%s) unexpected status %d", method, specPath, matchedPath, statusCode)
	}

	if len(respSpec.Content) == 0 {
		return nil
	}

	jsonMedia, hasJSON := respSpec.Content["application/json"]
	if !hasJSON || jsonMedia.Schema == nil {
		return nil
	}

	ct := strings.ToLower(strings.TrimSpace(strings.Split(contentType, ";")[0]))
	if ct != "application/json" {
		return fmt.Errorf("openapi: %s %s expected Content-Type application/json, got %q", method, specPath, contentType)
	}

	var val any
	if err := json.Unmarshal(body, &val); err != nil {
		return fmt.Errorf("openapi: %s %s invalid JSON body: %w", method, specPath, err)
	}
	return v.validateSchema(val, jsonMedia.Schema, fmt.Sprintf("%s %s [%d]", method, specPath, statusCode), 0)
}

func (v *OpenAPIValidator) matchOperation(method, specPath string) (openAPIOperation, string, bool) {
	if methods, ok := v.paths[specPath]; ok {
		if op, ok := methods[method]; ok {
			return op, specPath, true
		}
	}
	reqSegs := splitPath(specPath)
	for tpl, methods := range v.paths {
		if !strings.Contains(tpl, "{") {
			continue
		}
		op, ok := methods[method]
		if !ok {
			continue
		}
		tplSegs := splitPath(tpl)
		if len(tplSegs) != len(reqSegs) {
			continue
		}
		matched := true
		for i := range tplSegs {
			if strings.HasPrefix(tplSegs[i], "{") && strings.HasSuffix(tplSegs[i], "}") {
				if reqSegs[i] == "" {
					matched = false
					break
				}
				continue
			}
			if tplSegs[i] != reqSegs[i] {
				matched = false
				break
			}
		}
		if matched {
			return op, tpl, true
		}
	}
	return openAPIOperation{}, "", false
}

func splitPath(p string) []string {
	return strings.Split(strings.Trim(p, "/"), "/")
}

func (v *OpenAPIValidator) validateSyncStream(body []byte) error {
	scanner := bufio.NewScanner(bytes.NewReader(body))
	scanner.Buffer(make([]byte, 0, 64*1024), 4*1024*1024)
	lineNo := 0
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" {
			continue
		}
		lineNo++
		var raw map[string]json.RawMessage
		if err := json.Unmarshal([]byte(line), &raw); err != nil {
			return fmt.Errorf("sync stream line %d: invalid JSON: %w", lineNo, err)
		}
		var evType string
		if rawType, ok := raw["type"]; !ok || json.Unmarshal(rawType, &evType) != nil || evType == "" {
			return fmt.Errorf("sync stream line %d: missing or invalid type", lineNo)
		}
		rawAck, hasAck := raw["ack"]
		if !hasAck {
			return fmt.Errorf("sync stream line %d (%s): missing required ack", lineNo, evType)
		}
		trimmedAck := bytes.TrimSpace(rawAck)
		var ack string
		if len(trimmedAck) == 0 || trimmedAck[0] != '"' || json.Unmarshal(trimmedAck, &ack) != nil || ack == "" {
			return fmt.Errorf("sync stream line %d (%s): ack must be non-empty string, got %s", lineNo, evType, string(rawAck))
		}
		rawData, hasData := raw["data"]
		if !hasData {
			return fmt.Errorf("sync stream line %d (%s): missing required data", lineNo, evType)
		}
		var data any
		if err := json.Unmarshal(rawData, &data); err != nil {
			return fmt.Errorf("sync stream line %d (%s): invalid data JSON: %w", lineNo, evType, err)
		}
		schema, schemaName := v.lookupSyncSchema(evType)
		if schema == nil {
			return fmt.Errorf("sync stream line %d: no OpenAPI schema found for event type %q", lineNo, evType)
		}
		if err := v.validateSchema(data, schema, fmt.Sprintf("SyncStream line %d (%s)", lineNo, schemaName), 0); err != nil {
			return err
		}
	}
	return scanner.Err()
}

var syncSchemaAliases = map[string]string{
	"MemoryToAssetV1":       "SyncMemoryAssetV1",
	"MemoryToAssetV2":       "SyncMemoryAssetV1",
	"MemoryToAssetDeleteV1": "SyncMemoryAssetDeleteV1",
}

func (v *OpenAPIValidator) lookupSyncSchema(evType string) (*openAPISchema, string) {
	if mapped, ok := syncSchemaAliases[evType]; ok {
		if s, ok := v.schemas[mapped]; ok {
			return s, mapped
		}
	}
	if s, ok := v.schemas[evType]; ok {
		return s, evType
	}
	prefixed := "Sync" + evType
	if s, ok := v.schemas[prefixed]; ok {
		return s, prefixed
	}
	return nil, ""
}

func (v *OpenAPIValidator) validateSchema(val any, s *openAPISchema, at string, depth int) error {
	if s == nil {
		return nil
	}
	if depth > 40 {
		return fmt.Errorf("openapi: %s: schema recursion depth exceeded", at)
	}
	if s.Ref != "" {
		const prefix = "#/components/schemas/"
		if !strings.HasPrefix(s.Ref, prefix) {
			return fmt.Errorf("openapi: %s: unsupported $ref %q", at, s.Ref)
		}
		name := strings.TrimPrefix(s.Ref, prefix)
		target, ok := v.schemas[name]
		if !ok {
			return fmt.Errorf("openapi: %s: unresolved $ref %q", at, s.Ref)
		}
		return v.validateSchema(val, target, at, depth+1)
	}
	if len(s.AnyOf) > 0 {
		var errs []string
		for _, branch := range s.AnyOf {
			if err := v.validateSchema(val, branch, at, depth+1); err == nil {
				return nil
			} else {
				errs = append(errs, err.Error())
			}
		}
		return fmt.Errorf("openapi: %s: value %v did not match anyOf (%s)", at, val, strings.Join(errs, "; "))
	}

	if len(s.Type) > 0 && !matchesAnyType(val, s.Type) {
		return fmt.Errorf("openapi: %s: expected type %v, got %T (%v)", at, s.Type, val, val)
	}
	if len(s.Enum) > 0 && val != nil && !matchesEnum(val, s.Enum) {
		return fmt.Errorf("openapi: %s: value %v not in enum %v", at, val, s.Enum)
	}

	if obj, ok := val.(map[string]any); ok {
		for _, req := range s.Required {
			if _, exists := obj[req]; !exists {
				return fmt.Errorf("openapi: %s: missing required property %q", at, req)
			}
		}
		for prop, propSchema := range s.Properties {
			if propVal, exists := obj[prop]; exists {
				if err := v.validateSchema(propVal, propSchema, at+"."+prop, depth+1); err != nil {
					return err
				}
			}
		}
		if len(s.AdditionalProperties) > 0 && bytes.TrimSpace(s.AdditionalProperties)[0] == '{' {
			var addSchema openAPISchema
			if err := json.Unmarshal(s.AdditionalProperties, &addSchema); err == nil {
				for k, propVal := range obj {
					if _, declared := s.Properties[k]; declared {
						continue
					}
					if err := v.validateSchema(propVal, &addSchema, at+"."+k, depth+1); err != nil {
						return err
					}
				}
			}
		}
	}

	if arr, ok := val.([]any); ok && s.Items != nil {
		for i, elem := range arr {
			if err := v.validateSchema(elem, s.Items, fmt.Sprintf("%s[%d]", at, i), depth+1); err != nil {
				return err
			}
		}
	}
	return nil
}

func matchesAnyType(val any, allowed []string) bool {
	for _, t := range allowed {
		switch t {
		case "null":
			if val == nil {
				return true
			}
		case "boolean":
			if _, ok := val.(bool); ok {
				return true
			}
		case "string":
			if _, ok := val.(string); ok {
				return true
			}
		case "number":
			if _, ok := val.(float64); ok {
				return true
			}
		case "integer":
			if f, ok := val.(float64); ok && math.Trunc(f) == f {
				return true
			}
		case "array":
			if _, ok := val.([]any); ok {
				return true
			}
		case "object":
			if _, ok := val.(map[string]any); ok {
				return true
			}
		}
	}
	return false
}

func matchesEnum(val any, enum []any) bool {
	for _, e := range enum {
		if vb, err1 := json.Marshal(val); err1 == nil {
			if eb, err2 := json.Marshal(e); err2 == nil && bytes.Equal(vb, eb) {
				return true
			}
		}
	}
	return false
}
