package desktopdirectory

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
)

func (o *Operations) Open(ctx context.Context, s Selection) (any, error) {
	if len(s.Keys) != 1 {
		return nil, errors.New("select one item to open")
	}
	switch s.Action {
	case "openRemote":
		if s.Source != "site" {
			return nil, errors.New("select a site item")
		}
	case "openPayload", "openMetadata", "reveal":
		if s.Source != "workspace" {
			return nil, errors.New("select a local item")
		}
	default:
		return nil, errors.New("unsupported open action")
	}
	items, err := o.dir.Resolve(ctx, s.Source, s.ID, s.Action, s.Keys)
	if err != nil {
		return nil, err
	}
	item := items[0]
	if s.Action == "openMetadata" {
		return readItemMetadata(item)
	}
	target := item.URL
	if s.Action != "openRemote" {
		target, err = localTarget(s.Action, item)
		if err != nil {
			return nil, err
		}
	}
	if target == "" {
		return nil, errors.New("the selected item has no available target")
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	action := s.Action
	if action == "openPayload" && item.Kind == "workbook" {
		switch strings.ToLower(filepath.Ext(target)) {
		case ".twb", ".twbx":
			action = "openWorkbook"
		default:
			return nil, errors.New("This file is not a Tableau workbook (.twb or .twbx).")
		}
	}
	message, err := hostOpen(action, target)
	if err != nil {
		return nil, err
	}
	return map[string]string{"message": message}, nil
}

func localTarget(action string, it Item) (string, error) {
	if !filepath.IsAbs(it.Root) || !relativeItemPath(it.Path) {
		return "", errors.New("invalid registered workspace or item path")
	}
	root, err := filepath.EvalSymlinks(it.Root)
	if err != nil {
		return "", errors.New("the registered workspace is unavailable")
	}
	dir, err := filepath.EvalSymlinks(filepath.Join(root, filepath.FromSlash(it.Path)))
	if err != nil || !insideDirectory(root, dir) {
		return "", errors.New("the item folder is unavailable in its registered workspace")
	}
	info, err := os.Stat(dir)
	if err != nil || !info.IsDir() {
		return "", errors.New("the item folder is unavailable")
	}
	if action == "reveal" {
		return dir, nil
	}
	relative := it.Canonical
	if action != "openPayload" || !relativeItemPath(relative) || !strings.HasPrefix(relative, it.Path+"/") {
		return "", errors.New("the selected item has no valid payload path")
	}
	file, err := filepath.EvalSymlinks(filepath.Join(root, filepath.FromSlash(relative)))
	if err != nil || !insideDirectory(dir, file) {
		return "", errors.New("the selected file is unavailable in its artifact folder")
	}
	info, err = os.Stat(file)
	if err != nil || !info.Mode().IsRegular() {
		return "", errors.New("the selected file is unavailable")
	}
	return file, nil
}

func insideDirectory(dir, target string) bool {
	rel, err := filepath.Rel(dir, target)
	return err == nil && rel != "." && filepath.IsLocal(rel)
}
