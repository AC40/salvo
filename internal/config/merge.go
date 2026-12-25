package config

import (
	"bytes"
	"reflect"

	"github.com/BurntSushi/toml"
)

// table is a config, or a part of it, as TOML sees it.
type table = map[string]any

// table returns the config as nested maps.
func (c *Config) table() (table, error) {
	var buf bytes.Buffer
	if err := toml.NewEncoder(&buf).Encode(c); err != nil {
		return nil, err
	}
	t := table{}
	_, err := toml.Decode(buf.String(), &t)
	return t, err
}

// merge brings the changes that other processes made to the file since c read
// it into c. Where both changed the same value, c wins.
func (c *Config) merge() error {
	disk, err := LoadFrom(c.path)
	if err != nil {
		return err
	}
	if reflect.DeepEqual(disk.base, c.base) {
		return nil
	}
	mine, err := c.table()
	if err != nil {
		return err
	}
	var buf bytes.Buffer
	if err := toml.NewEncoder(&buf).Encode(mergeTables(c.base, mine, disk.base, 0)); err != nil {
		return err
	}
	m := &Config{}
	if _, err := toml.Decode(buf.String(), m); err != nil {
		return err
	}
	m.init()
	c.Version, c.Settings = m.Version, m.Settings
	c.Providers = mergeInto(c.Providers, m.Providers)
	c.Machines = mergeInto(c.Machines, m.Machines)
	return nil
}

// mergeInto gives old the content of now. Entries that stay keep their
// address, because callers may hold them.
func mergeInto[T any](old, now map[string]*T) map[string]*T {
	for k, v := range now {
		if o := old[k]; o != nil {
			*o = *v
			now[k] = o
		}
	}
	return now
}

// mergeTables returns theirs with every change that leads from base to mine.
// depth is 0 for the whole file, 1 for the list of machines and 2 for one
// machine.
func mergeTables(base, mine, theirs table, depth int) table {
	out := table{}
	for k, v := range theirs {
		out[k] = v
	}
	for k := range base {
		if _, ok := mine[k]; !ok {
			delete(out, k)
		}
	}
	for k, v := range mine {
		was, had := base[k]
		if had && reflect.DeepEqual(was, v) {
			continue
		}
		vt, ok := v.(table)
		tt, theirsHas := theirs[k].(table)
		wt, _ := was.(table)
		switch {
		case !ok:
			out[k] = v
		case depth == 0, had && theirsHas:
			out[k] = mergeTables(wt, vt, tt, depth+1)
		case had && depth == 1:
			// They removed this machine or account while c changed something
			// in it. It stays removed: its volume may be gone.
		default:
			out[k] = v
		}
	}
	return out
}
