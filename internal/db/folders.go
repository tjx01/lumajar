package db

import (
	"context"
	"fmt"
	"path"
	"sort"
	"strings"
)

// FormatLogicalFolder converts (externalLibrary, originalPath) into the canonical folder view path:
// managed root is ".", managed subdirs are relative POSIX paths (e.g. "2025/12"),
// external root is "external/<name>", and external subdirs are "external/<name>/<rel_dir>".
func FormatLogicalFolder(externalLibrary, originalPath string) string {
	norm := strings.ReplaceAll(originalPath, `\`, "/")
	dir := path.Dir(norm)
	if dir == "" || dir == "/" {
		dir = "."
	}
	dir = strings.TrimPrefix(dir, "./")
	if externalLibrary == "" {
		return dir
	}
	if dir == "." || dir == "" {
		return "external/" + externalLibrary
	}
	return "external/" + externalLibrary + "/" + dir
}

// ParseLogicalFolder splits a canonical logical folder path into (externalLibrary, relDir, valid).
func ParseLogicalFolder(logicalPath string) (externalLibrary, relDir string, ok bool) {
	if logicalPath == "" || strings.ContainsRune(logicalPath, 0) || strings.Contains(logicalPath, `\`) {
		return "", "", false
	}
	if logicalPath == "." {
		return "", ".", true
	}
	if strings.HasPrefix(logicalPath, "/") || strings.HasSuffix(logicalPath, "/") {
		return "", "", false
	}
	parts := strings.Split(logicalPath, "/")
	for _, seg := range parts {
		if seg == "" || seg == "." || seg == ".." {
			return "", "", false
		}
	}
	if parts[0] == "external" {
		if len(parts) < 2 {
			return "", "", false
		}
		if len(parts) == 2 {
			return parts[1], ".", true
		}
		return parts[1], strings.Join(parts[2:], "/"), true
	}
	return "", logicalPath, true
}

// ListUniqueFolderPaths returns sorted unique logical folder paths for active timeline assets.
func (s *Store) ListUniqueFolderPaths(ctx context.Context, ownerID string) ([]string, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT external_library, original_path
		FROM assets
		WHERE owner_id = ? AND `+sqlNotTrashed+` AND visibility = 'timeline'
	`, ownerID)
	if err != nil {
		return nil, fmt.Errorf("list folder paths: %w", err)
	}
	defer rows.Close()

	seen := make(map[string]struct{})
	for rows.Next() {
		var extLib, origPath string
		if err := rows.Scan(&extLib, &origPath); err != nil {
			return nil, fmt.Errorf("scan folder path: %w", err)
		}
		folder := FormatLogicalFolder(extLib, origPath)
		seen[folder] = struct{}{}
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate folder paths: %w", err)
	}

	out := make([]string, 0, len(seen))
	for p := range seen {
		out = append(out, p)
	}
	sort.Strings(out)
	return out, nil
}

// ListAssetsByFolder returns active timeline assets whose canonical logical folder matches logicalPath.
func (s *Store) ListAssetsByFolder(ctx context.Context, ownerID, logicalPath string) ([]SearchAssetRow, error) {
	extLib, relDir, ok := ParseLogicalFolder(logicalPath)
	if !ok {
		return []SearchAssetRow{}, nil
	}

	const normPathExpr = `CASE WHEN substr(REPLACE(a.original_path, '\', '/'), 1, 2) = './' THEN substr(REPLACE(a.original_path, '\', '/'), 3) ELSE REPLACE(a.original_path, '\', '/') END`
	conds := []string{
		"a.owner_id = ?",
		"a.external_library = ?",
		sqlANotTrashed,
		"a.visibility = 'timeline'",
	}
	args := []any{ownerID, extLib}
	if relDir == "." {
		conds = append(conds, "instr("+normPathExpr+", '/') = 0")
	} else {
		escaped := escapeLikePattern(relDir)
		conds = append(conds, normPathExpr+` LIKE ? ESCAPE '\' AND `+normPathExpr+` NOT LIKE ? ESCAPE '\'`)
		args = append(args, escaped+"/%", escaped+"/%/%")
	}

	query := fmt.Sprintf(`%s WHERE %s ORDER BY julianday(a.local_date_time) DESC, a.id DESC`,
		searchAssetSelectCols, strings.Join(conds, " AND "))

	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("list assets by folder: %w", err)
	}
	defer rows.Close()

	out := make([]SearchAssetRow, 0)
	for rows.Next() {
		row, err := scanSearchAssetRow(rows)
		if err != nil {
			return nil, fmt.Errorf("scan folder asset row: %w", err)
		}
		// Defense in depth against case-insensitive SQLite LIKE matches or unusual double slashes.
		if FormatLogicalFolder(row.Asset.ExternalLibrary, row.Asset.OriginalPath) != logicalPath {
			continue
		}
		out = append(out, row)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate folder asset rows: %w", err)
	}
	return out, nil
}
