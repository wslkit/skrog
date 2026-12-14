package config

import (
	"encoding/xml"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// The Group Policy template (admx/, #657) writes values the machine layer
// reads, so it is checked against the same validators: a policy that wrote a
// key or a value \`skrog config set\` would refuse would turn into a machine
// layer that fails to load on every managed laptop.

type admxFile struct {
	Policies []struct {
		Name         string `xml:"name,attr"`
		Class        string `xml:"class,attr"`
		Key          string `xml:"key,attr"`
		DisplayName  string `xml:"displayName,attr"`
		ExplainText  string `xml:"explainText,attr"`
		Presentation string `xml:"presentation,attr"`
		Enums        []struct {
			ValueName string   `xml:"valueName,attr"`
			Values    []string `xml:"item>value>string"`
		} `xml:"elements>enum"`
		Texts []struct {
			ValueName string `xml:"valueName,attr"`
		} `xml:"elements>text"`
	} `xml:"policies>policy"`
}

type admlFile struct {
	Strings []struct {
		ID string `xml:"id,attr"`
	} `xml:"resources>stringTable>string"`
	Presentations []struct {
		ID string `xml:"id,attr"`
	} `xml:"resources>presentationTable>presentation"`
}

func readXML(t *testing.T, path string, v any) {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := xml.Unmarshal(b, v); err != nil {
		t.Fatalf("%s: %v", path, err)
	}
}

func TestADMXMatchesTheMachineLayer(t *testing.T) {
	root := filepath.Join("..", "..", "admx")
	var admx admxFile
	var adml admlFile
	readXML(t, filepath.Join(root, "skrog.admx"), &admx)
	readXML(t, filepath.Join(root, "en-US", "skrog.adml"), &adml)
	if len(admx.Policies) == 0 {
		t.Fatal("no policies in skrog.admx")
	}

	strs, pres := map[string]bool{}, map[string]bool{}
	for _, s := range adml.Strings {
		strs[s.ID] = true
	}
	for _, p := range adml.Presentations {
		pres[p.ID] = true
	}
	ref := func(s, kind string) string {
		return strings.TrimSuffix(strings.TrimPrefix(s, "$("+kind+"."), ")")
	}

	perMode := map[string]map[string]bool{"Locked": {}, "Defaults": {}}
	for _, p := range admx.Policies {
		mode := strings.TrimPrefix(p.Key, `Software\Policies\Skrog\Config\`)
		if perMode[mode] == nil {
			t.Errorf("%s writes %s, not Config\\Locked or Config\\Defaults", p.Name, p.Key)
			continue
		}
		if p.Class != "Machine" {
			t.Errorf("%s is class %q; only HKLM is read", p.Name, p.Class)
		}
		for _, r := range []struct{ id, kind string }{
			{ref(p.DisplayName, "string"), "string"}, {ref(p.ExplainText, "string"), "string"},
		} {
			if !strs[r.id] {
				t.Errorf("%s: no ADML string %q", p.Name, r.id)
			}
		}
		if !pres[ref(p.Presentation, "presentation")] {
			t.Errorf("%s: no ADML presentation", p.Name)
		}

		if len(p.Enums)+len(p.Texts) != 1 {
			t.Errorf("%s: want exactly one element, got %d enums and %d texts", p.Name, len(p.Enums), len(p.Texts))
			continue
		}
		var key string
		var values []string
		if len(p.Enums) == 1 {
			key, values = p.Enums[0].ValueName, p.Enums[0].Values
		} else {
			key = p.Texts[0].ValueName
		}
		validate, ok := validators[key]
		if !ok || notLockable[key] {
			t.Errorf("%s writes %q, which the machine layer refuses", p.Name, key)
			continue
		}
		for _, v := range values {
			if n, err := validate(v); err != nil || n != v {
				t.Errorf("%s offers %s=%q; config normalizes it to %q (%v)", p.Name, key, v, n, err)
			}
		}
		if perMode[mode][key] {
			t.Errorf("%s: a second %s policy for %s", p.Name, mode, key)
		}
		perMode[mode][key] = true
	}
	// Every setting offered as a lock is offered as a default, and the other
	// way round: the two categories are one list.
	for k := range perMode["Locked"] {
		if !perMode["Defaults"][k] {
			t.Errorf("%s can be locked but not defaulted", k)
		}
	}
	for k := range perMode["Defaults"] {
		if !perMode["Locked"][k] {
			t.Errorf("%s can be defaulted but not locked", k)
		}
	}
}
