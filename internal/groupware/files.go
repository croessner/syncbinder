// Copyright (C) 2026 Christian Rößner
//
// SPDX-License-Identifier: GPL-3.0-only

package groupware

import (
	"cmp"
	"context"
	"encoding/base64"
	"errors"
	"net/http"
	"net/url"
	"slices"
	"strings"

	"github.com/croessner/syncbinder/internal/jsobj"
	"github.com/croessner/syncbinder/internal/store"
)

// A place where an object can refer to a file.
type place struct {
	at             Object
	uri, mediaType string // the names of the properties
	pointer        string
	photo          bool
	in             Object // that holds it under key
	key            string
}

// places finds all of them: the media of a contact and the links of an event,
// also in what changes for single languages or occurrences.
func places(o Object) (all []place) {
	add := func(v any, pointer, uri, mediaType string) {
		in, _ := v.(Object)
		for _, key := range jsobj.Keys(v) {
			if e := jsobj.Inner(v, key); e != nil {
				all = append(all, place{e, uri, mediaType, pointer + "/" + key, e["kind"] == "photo", in, key})
			}
		}
	}

	add(o["media"], "media", "uri", "mediaType")

	for _, holder := range []struct{ name, in string }{{"links", ""}, {"locations", "links"}, {"participants", "links"}} {
		if holder.in == "" {
			add(o[holder.name], holder.name, "href", "contentType")

			continue
		}

		for _, key := range jsobj.Keys(o[holder.name]) {
			add(jsobj.Inner(o[holder.name], key)[holder.in], holder.name+"/"+key+"/"+holder.in, "href", "contentType")
		}
	}

	for _, name := range []string{"recurrenceOverrides", "localizations"} {
		for _, key := range jsobj.Keys(o[name]) {
			patch := jsobj.Inner(o[name], key)
			add(patch["media"], name+"/"+key+"/media", "uri", "mediaType")
			add(patch["links"], name+"/"+key+"/links", "href", "contentType")

			// A pointer may also lead right to one of them.
			for _, pointer := range jsobj.Keys(patch) {
				path := jsobj.Path(pointer)
				if e, _ := patch[pointer].(Object); e != nil && len(path) == 2 {
					switch path[0] {
					case "media":
						all = append(all, place{e, "uri", "mediaType", name + "/" + key + "/" + pointer, e["kind"] == "photo", patch, pointer})
					case "links":
						all = append(all, place{e, "href", "contentType", name + "/" + key + "/" + pointer, false, patch, pointer})
					}
				}
			}
		}
	}

	return all
}

// Files returns the IDs of the files that an object refers to.
func Files(o Object) []string {
	ids := []string{}

	for _, p := range places(o) {
		if id := jsobj.Text(p.at, "blobId"); id != "" && !slices.Contains(ids, id) {
			ids = append(ids, id)
		}
	}

	return ids
}

// ReplaceFiles calls f with each reference to a file: the object, the ID, and
// the name of the property for the type of the file.
func ReplaceFiles(o Object, f func(at Object, id, mediaType string) error) error {
	for _, p := range places(o) {
		if id := jsobj.Text(p.at, "blobId"); id != "" {
			if err := f(p.at, id, p.mediaType); err != nil {
				return err
			}
		}
	}

	return nil
}

// DataURI takes a data: URI apart.
func DataURI(s string) (mediaType string, data []byte, ok bool) {
	head, body, found := strings.Cut(s, ",")
	if len(head) < 5 || !strings.EqualFold(head[:5], "data:") || !found {
		return "", nil, false
	}

	mediaType, coded := strings.CutSuffix(head[5:], ";base64")
	if !coded {
		text, err := url.PathUnescape(body)

		return mediaType, []byte(text), err == nil
	}

	data, err := base64.StdEncoding.DecodeString(strings.TrimRight(body, "=") + strings.Repeat("=", (4-len(strings.TrimRight(body, "="))%4)%4))

	return mediaType, data, err == nil
}

// waiting is how many of the largest files each person may have in an account
// that nothing refers to yet. They do not count for the quota of the account.
const waiting = 20

// Upload stores a file. Unless something refers to it, it goes away after some
// time, or before when the same person needs the space for others.
func (w *Writer) Upload(ctx context.Context, mediaType string, data []byte) (*store.File, error) {
	if !w.IsOwner() && !slices.ContainsFunc(jsobj.SortedKeys(w.rights), func(id string) bool { return w.rights[id]&(MayWriteAll|MayWriteOwn) != 0 }) {
		return nil, errRights
	}

	limits := w.User.Tenant.Limits
	if len(data) > limits.FileBytes {
		return nil, &Refusal{Kind: ErrTooLarge}
	}

	most := min(waiting*int64(limits.FileBytes), limits.Bytes)
	if int64(len(data)) > most {
		return nil, &Refusal{Kind: ErrOverQuota}
	}

	f := &store.File{Type: mediaType, Data: data}
	f.Name()

	if err := w.c.MakeRoom(ctx, w.User.Subject, f.ID, most-int64(len(data))); err != nil {
		return nil, err
	}

	return f, w.c.AddFile(ctx, f, w.User.Subject)
}

// MayFetch reports whether the user may read a file: because they uploaded it,
// or because it belongs to something that they see. What nothing refers to is
// for those who uploaded it only (RFC 8620, section 6.1).
func (r *Reader) MayFetch(ctx context.Context, f *store.File) (bool, error) {
	var open []string

	for id, rights := range r.rights {
		if rights&MayReadPrivate != 0 {
			open = append(open, id)
		}
	}

	kinds, err := r.FileKinds(ctx, f.ID, open...)
	if err != nil || len(kinds) > 0 {
		return slices.ContainsFunc(kinds, r.User.May), err
	}

	return slices.Contains(f.By, r.User.Subject), nil
}

// absorb takes the files out of an object that lie in it, and checks those that
// it refers to. The files are stored with the object.
func (w *Writer) absorb(ctx context.Context, n *store.Item) error {
	var own []place

	for _, p := range places(n.Data) {
		uri := jsobj.Text(p.at, p.uri)
		if len(uri) < 5 || !strings.EqualFold(uri[:5], "data:") {
			if p.at["blobId"] != nil {
				own = append(own, p)
			}

			continue
		}

		if err := w.keep(p); err != nil {
			return err
		}

		own = append(own, p)
	}

	for _, p := range own {
		if err := w.checkFile(ctx, p); err != nil {
			return err
		}
	}

	return nil
}

// keep takes out the file that lies in a data: URI.
func (w *Writer) keep(p place) error {
	kind, data, ok := DataURI(jsobj.Text(p.at, p.uri))
	if !ok {
		return invalid(p.pointer+"/"+p.uri, "not a data: URI")
	}

	kind = cmp.Or(jsobj.Text(p.at, p.mediaType), kind, "text/plain;charset=US-ASCII")

	if len(data) > w.User.Tenant.Limits.FileBytes {
		return &Refusal{Kind: ErrTooLarge}
	}

	f := &store.File{Type: kind, Data: data}
	f.Name()
	w.files[f.ID] = f
	w.stored += int64(len(data))

	delete(p.at, p.uri)

	p.at["blobId"], p.at[p.mediaType] = f.ID, kind

	return nil
}

func (w *Writer) checkFile(ctx context.Context, p place) error {
	f := w.files[jsobj.Text(p.at, "blobId")]
	if f == nil {
		var err error
		if f, err = w.File(ctx, jsobj.Text(p.at, "blobId")); errors.Is(err, store.ErrNotFound) {
			return invalid(p.pointer+"/blobId", "no such file")
		} else if err != nil {
			return err
		}

		if ok, err := w.MayFetch(ctx, f); err != nil {
			return err
		} else if !ok {
			return invalid(p.pointer+"/blobId", "no such file")
		}

		if !f.Used && !slices.Contains(w.taken, f.ID) {
			w.taken, w.stored = append(w.taken, f.ID), w.stored+int64(f.Size)
		}
	}

	if p.at[p.mediaType] == nil {
		p.at[p.mediaType] = f.Type
	}

	if p.photo && !strings.HasPrefix(http.DetectContentType(f.Data), "image/") && !imageOf(f.Data) {
		return invalid(p.pointer+"/blobId", "not an image")
	}

	return nil
}

// imageOf recognizes the kinds of images that the standard library does not.
func imageOf(data []byte) bool {
	if len(data) >= 12 && string(data[4:8]) == "ftyp" {
		return slices.Contains([]string{"heic", "heix", "mif1", "msf1", "avif", "avis"}, string(data[8:12]))
	}

	head := strings.ToLower(string(data[:min(len(data), 512)]))

	return strings.Contains(head, "<svg")
}

// Embed returns the object with its files in it, for a format that cannot
// refer to them.
func (r *Reader) Embed(ctx context.Context, o Object) (Object, error) {
	if len(Files(o)) == 0 {
		return o, nil
	}

	o = jsobj.Clone(o)

	for _, p := range places(o) {
		id := jsobj.Text(p.at, "blobId")
		if id == "" {
			continue
		}

		delete(p.at, "blobId")

		if p.at[p.uri] != nil {
			continue
		}

		f, err := r.File(ctx, id)
		if err != nil {
			return nil, err
		}

		kind := f.Type
		if t := jsobj.Text(p.at, p.mediaType); t != "" {
			kind = t
		}

		p.at[p.uri] = "data:" + kind + ";base64," + base64.StdEncoding.EncodeToString(f.Data)
	}

	return o, nil
}
