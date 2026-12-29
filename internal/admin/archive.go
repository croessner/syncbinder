// Copyright (C) 2026 Christian Rößner
//
// SPDX-License-Identifier: GPL-3.0-only

package admin

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"fmt"
	"io"
	"slices"
	"strings"

	"github.com/croessner/syncbinder/internal/davserver"
	"github.com/croessner/syncbinder/internal/groupware"
	"github.com/croessner/syncbinder/internal/store"
)

// An archive holds a whole account: account.json, and for each collection a
// directory with collection.json and its contents.

const (
	accountFile    = "account.json"
	collectionFile = "collection.json"
)

var contentsFile = map[string]string{"calendar": "calendar.ics", "addressbook": "contacts.vcf"}

// Archive writes an account as an archive.
func (a *Admin) Archive(ctx context.Context, tenant, subject string) ([]byte, error) {
	u, found, err := a.user(ctx, tenant, subject)
	if err != nil {
		return nil, err
	}

	var (
		b bytes.Buffer
		z = zip.NewWriter(&b)
	)

	add := func(name string, data []byte) error {
		w, err := z.Create(name)
		if err == nil {
			_, err = w.Write(data)
		}

		return err
	}

	describe := func(name string, v any) error {
		raw, err := json.Marshal(v, jsontext.WithIndent("  "), json.Deterministic(true))
		if err != nil {
			return err
		}

		return add(name, append(raw, '\n'))
	}

	if err := describe(accountFile, showAccount(found)); err != nil {
		return nil, err
	}

	err = a.Service.Read(ctx, u, func(r *groupware.Reader) error {
		for _, k := range []store.Kind{store.Calendar, store.AddressBook} {
			all, err := r.Collections(ctx, k)
			if err != nil {
				return err
			}

			for _, c := range all {
				one, err := showCollection(ctx, r, c)
				if err != nil {
					return err
				}

				text, _, err := a.Files.Export(ctx, r, c)
				if err != nil {
					return err
				}

				if err := describe(c.ID+"/"+collectionFile, one); err != nil {
					return err
				}

				if one.Resources > 0 {
					err = add(c.ID+"/"+contentsFile[one.Kind], []byte(text))
				}

				if err != nil {
					return err
				}
			}
		}

		return nil
	})
	if err == nil {
		err = z.Close()
	}

	return b.Bytes(), err
}

// Restored says what became of each collection of an archive.
type Restored struct {
	Collections []RestoredCollection `json:"collections"`
}

// RestoredCollection is one of them.
type RestoredCollection struct {
	Collection Collection        `json:"collection"`
	Report     *davserver.Report `json:"report"`
}

// Restore reads an archive into an account. Collections with the same path are
// used as they are, the others are created.
func (a *Admin) Restore(ctx context.Context, tenant, subject string, archive []byte, replace bool) (*Restored, error) {
	u, _, err := a.user(ctx, tenant, subject)
	if err != nil {
		return nil, err
	}

	files, err := unpack(archive, most(u.Tenant))
	if err != nil {
		return nil, err
	}

	out := &Restored{Collections: []RestoredCollection{}}

	names := []string{}

	for name := range files {
		if strings.HasSuffix(name, "/"+collectionFile) {
			names = append(names, name)
		}
	}

	slices.Sort(names)

	for _, name := range names {
		var was Collection
		if json.Unmarshal(files[name], &was) != nil || contentsFile[was.Kind] == "" {
			return out, wrong(name + " does not describe a collection")
		}

		c, err := a.place(ctx, u, was)
		if err != nil {
			return out, err
		}

		one := RestoredCollection{c, &davserver.Report{Refused: []davserver.Refused{}}}

		if text := files[strings.TrimSuffix(name, collectionFile)+contentsFile[was.Kind]]; text != nil {
			if one.Report, err = a.Files.Import(ctx, u, kinds[was.Kind], c.ID, string(text), replace); err != nil {
				return out, err
			}
		}

		one.Collection.Resources += one.Report.Added
		out.Collections = append(out.Collections, one)
	}

	return out, nil
}

// place finds or creates the collection for one of an archive.
func (a *Admin) place(ctx context.Context, u *groupware.User, was Collection) (out Collection, err error) {
	return out, a.Service.Write(ctx, u, func(w *groupware.Writer) error {
		all, err := w.Collections(ctx, kinds[was.Kind])
		if err != nil {
			return err
		}

		for _, c := range all {
			if c.Name == was.Path {
				out, err = showCollection(ctx, &w.Reader, c)

				return err
			}
		}

		if was.Settings == nil {
			was.Settings = groupware.Object{}
		}

		c, err := w.AddCollection(ctx, kinds[was.Kind], was.Path, was.Settings)
		if err != nil {
			return err
		}

		out, err = finish(ctx, w, c, was.Default)

		return err
	})
}

// most is the size of what may be read into an account at once: everything that
// fits into one can be exported, and the text formats need more room.
func most(t *groupware.Tenant) int64 { return 2*t.Limits.Bytes + maxFile }

// ArchivedAccount returns the account that an archive was made of.
func ArchivedAccount(archive []byte) (a Account, err error) {
	z, err := zip.NewReader(bytes.NewReader(archive), int64(len(archive)))
	if err != nil {
		return a, wrong("the archive is no ZIP file")
	}

	var raw []byte

	if f, err := z.Open(accountFile); err == nil {
		raw, _ = io.ReadAll(io.LimitReader(f, maxJSON))
		_ = f.Close()
	}

	if json.Unmarshal(raw, &a) != nil || a.Subject == "" {
		return a, wrong("the archive has no " + accountFile)
	}

	return a, nil
}

func unpack(archive []byte, left int64) (map[string][]byte, error) {
	z, err := zip.NewReader(bytes.NewReader(archive), int64(len(archive)))
	if err != nil {
		return nil, wrong("the archive is no ZIP file")
	}

	files := map[string][]byte{}

	for _, f := range z.File {
		r, err := f.Open()
		if err != nil {
			return nil, wrong(fmt.Sprintf("the archive cannot be read: %v", err))
		}

		data, err := io.ReadAll(io.LimitReader(r, left+1))
		_ = r.Close()

		if left -= int64(len(data)); err != nil || left < 0 {
			return nil, wrong("the archive is damaged or too large")
		}

		files[f.Name] = data
	}

	return files, nil
}
