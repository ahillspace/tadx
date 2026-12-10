package artifact

import (
	"archive/zip"
	"bytes"
	"context"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestReadWorkbookEmbeddedSourcesUsesOnlyTheBoundedPrimaryDefinition(t *testing.T) {
	const primary = `<workbook><datasources><datasource caption="Local extract"><connection class="federated"/></datasource><datasource caption="Shared"><connection class="sqlproxy"/></datasource></datasources></workbook>`
	for _, test := range []struct {
		name, definition string
		want             []string
	}{
		{"uses the top-level workbook", primary, []string{"Local extract"}},
		{"limits the expanded definition", "<workbook><description>" + strings.Repeat("x", 8<<20) + "</description></workbook>", nil},
	} {
		t.Run(test.name, func(t *testing.T) {
			file, err := os.Create(filepath.Join(t.TempDir(), "book.twbx"))
			if err != nil {
				t.Fatal(err)
			}
			defer file.Close()
			writer := zip.NewWriter(file)
			for _, pair := range [][2]string{{"book.twb", test.definition}, {"Data/nested.twb", "<not-a-workbook/>"}} {
				entry, err := writer.Create(pair[0])
				if err != nil {
					t.Fatal(err)
				}
				if _, err := io.WriteString(entry, pair[1]); err != nil {
					t.Fatal(err)
				}
			}
			if err := writer.Close(); err != nil {
				t.Fatal(err)
			}
			got, err := ReadWorkbookEmbeddedSources(t.Context(), file)
			if test.want == nil {
				if err == nil || !strings.Contains(err.Error(), "preview limit") {
					t.Fatalf("oversized embedded-source preview = %v, %v", got, err)
				}
			} else if err != nil || !slices.Equal(got, test.want) {
				t.Fatalf("embedded sources = %v, %v; want %v", got, err, test.want)
			}
		})
	}
}

func TestReadNativeValidatesWithoutWritingOrRewriting(t *testing.T) {
	for _, test := range []struct {
		name, kind, body string
		valid            bool
	}{
		{"book.twb", "workbook", "<workbook/>", true}, {"source.tds", "datasource", "<datasource><relation datasource-url=\"parent\"/></datasource>", true}, {"prep.tfl", "flow", `{"nodes":{}}`, true},
		{"wrong.twb", "workbook", "<datasource/>", false}, {"broken.tds", "datasource", "<datasource>", false}, {"bad.tfl", "flow", "[]", false}, {"bad.exe", "workbook", "<workbook/>", false},
	} {
		t.Run(test.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), test.name)
			os.WriteFile(path, []byte(test.body), 0600)
			result, err := ReadNative(context.Background(), path, test.kind)
			if (err == nil) != test.valid {
				t.Fatalf("result=%#v err=%v", result, err)
			}
			after, _ := os.ReadFile(path)
			if string(after) != test.body {
				t.Fatal("native payload changed")
			}
			if test.valid && (result.Fingerprint == "" || result.Size != int64(len(test.body))) {
				t.Fatalf("result=%#v", result)
			}
		})
	}
}

func TestReadNativePackageRequiresUnambiguousDefinition(t *testing.T) {
	for _, count := range []int{0, 1, 2} {
		var data bytes.Buffer
		archive := zip.NewWriter(&data)
		for i := 0; i < count; i++ {
			name := []string{"first.twb", "second.twb"}[i]
			entry, _ := archive.Create(name)
			entry.Write([]byte("<workbook/>"))
		}
		archive.Close()
		path := filepath.Join(t.TempDir(), "book.twbx")
		os.WriteFile(path, data.Bytes(), 0600)
		_, err := ReadNative(context.Background(), path, "workbook")
		if (err == nil) != (count == 1) {
			t.Fatalf("count%d err=%v", count, err)
		}
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := ReadNative(ctx, "missing.twb", "workbook"); err != context.Canceled {
		t.Fatalf("cancel=%v", err)
	}
}

func TestReadNativePackageUsesOnlyTopLevelDefinition(t *testing.T) {
	for _, test := range []struct {
		name, kind, file string
		entries          [][2]string
		valid            bool
		composition      string
	}{
		{"nested workbook only", "workbook", "book.twbx", [][2]string{{"Data/deep/inner.twb", "<workbook/>"}}, false, ""},
		{"backslash nested workbook only", "workbook", "book.twbx", [][2]string{{`Data\inner.twb`, "<workbook/>"}}, false, ""},
		{"top workbook with nested workbook", "workbook", "book.twbx", [][2]string{{"top.twb", "<workbook/>"}, {"Data/extra/embedded.twb", "<workbook>"}}, true, ""},
		{"top datasource with nested datasource", "datasource", "source.tdsx", [][2]string{{"real.tds", "<datasource/>"}, {"Data/sub/other.tds", `<datasource><relation datasource-url="parent"/></datasource>`}}, true, CompositionStatusOrdinary},
		{"nested datasource only", "datasource", "source.tdsx", [][2]string{{"Data/sub/other.tds", "<datasource/>"}}, false, ""},
		{"top flow with nested flow", "flow", "prep.tflx", [][2]string{{"flow", `{"nodes":{}}`}, {"Data/flow", "[]"}}, true, ""},
		{"nested flow only", "flow", "prep.tflx", [][2]string{{"Data/flow", `{"nodes":{}}`}}, false, ""},
	} {
		t.Run(test.name, func(t *testing.T) {
			var data bytes.Buffer
			archive := zip.NewWriter(&data)
			for _, item := range test.entries {
				entry, err := archive.Create(item[0])
				if err != nil {
					t.Fatal(err)
				}
				entry.Write([]byte(item[1]))
			}
			if err := archive.Close(); err != nil {
				t.Fatal(err)
			}
			path := filepath.Join(t.TempDir(), test.file)
			if err := os.WriteFile(path, data.Bytes(), 0600); err != nil {
				t.Fatal(err)
			}
			result, err := ReadNative(context.Background(), path, test.kind)
			if (err == nil) != test.valid {
				t.Fatalf("result=%#v err=%v", result, err)
			}
			if err != nil && !strings.Contains(err.Error(), "top-level") {
				t.Fatalf("error does not name the top-level rule: %v", err)
			}
			if result.CompositionStatus != test.composition {
				t.Fatalf("composition = %q", result.CompositionStatus)
			}
		})
	}
}

func TestReadNativeDatasourceReportsItsContentURL(t *testing.T) {
	path := filepath.Join(t.TempDir(), "Sales.tds")
	if err := os.WriteFile(path, []byte(`<datasource><repository-location id='SalesMargin' path='/datasources' revision='1.0' /></datasource>`), 0o600); err != nil {
		t.Fatal(err)
	}
	native, err := ReadNative(context.Background(), path, "datasource")
	if err != nil || native.ContentURL != "SalesMargin" || native.CompositionStatus != CompositionStatusOrdinary {
		t.Fatalf("native=%#v err=%v", native, err)
	}
}

func TestReadNativeAcceptsAFileLargerThanOneGiB(t *testing.T) {
	path := filepath.Join(t.TempDir(), "extract.hyper")
	file, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	const size = 1<<30 + 1
	if err := file.Truncate(size); err != nil {
		t.Fatal(err)
	}
	if err := file.Close(); err != nil {
		t.Fatal(err)
	}
	result, err := ReadNative(context.Background(), path, "datasource")
	if err != nil {
		t.Fatal(err)
	}
	if result.Size != size || result.Fingerprint == "" {
		t.Fatalf("result=%#v", result)
	}
}
