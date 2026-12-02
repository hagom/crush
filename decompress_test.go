package main

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"compress/gzip"
	"crypto/rand"
	"io"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestDecompressNoFiles(t *testing.T) {
	opts := DecompressOptions{}
	err := DoDecompress(nil, opts)
	if err == nil {
		t.Error("DoDecompress with nil files should error")
	}
}

func TestDecompressDryRun(t *testing.T) {
	opts := DecompressOptions{
		DryRun: true,
	}
	err := DoDecompress([]string{"test.tar.gz"}, opts)
	if err != nil {
		t.Errorf("DoDecompress dry-run = %v", err)
	}
}

func makeGz(t *testing.T, src, dst string) {
	t.Helper()
	tool := "pigz"
	if !hasTool(tool) {
		tool = "gzip"
	}
	if !hasTool(tool) {
		t.Skip("ni pigz ni gzip disponibles")
	}
	in, err := os.Open(src)
	if err != nil {
		t.Fatal(err)
	}
	defer in.Close()
	out, err := os.Create(dst)
	if err != nil {
		t.Fatal(err)
	}
	defer out.Close()
	cmd := exec.Command(tool, "-c", "-9")
	cmd.Stdin = in
	cmd.Stdout = out
	if err := cmd.Run(); err != nil {
		t.Fatal(err)
	}
}

func TestDecompressSingleCleanupOnError(t *testing.T) {
	tmpDir := t.TempDir()
	src := filepath.Join(tmpDir, "source.txt")
	if err := os.WriteFile(src, []byte(strings.Repeat("contenido repetido ", 1000)), 0644); err != nil {
		t.Fatal(err)
	}
	gz := filepath.Join(tmpDir, "data.txt.gz")
	makeGz(t, src, gz)
	os.Remove(src)

	fi, err := os.Stat(gz)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Truncate(gz, fi.Size()*6/10); err != nil {
		t.Fatal(err)
	}

	err = DoDecompress([]string{gz}, DecompressOptions{OutputDir: tmpDir})
	if err == nil {
		t.Fatal("Esperaba error por .gz truncado, no hubo")
	}

	entries, err := os.ReadDir(tmpDir)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 || entries[0].Name() != "data.txt.gz" {
		t.Errorf("Tras el fallo debería quedar solo el original data.txt.gz, quedó: %v", entries)
	}
}

func TestDecompressPreExistingKept(t *testing.T) {
	tmpDir := t.TempDir()
	src := filepath.Join(tmpDir, "source.txt")
	if err := os.WriteFile(src, []byte(strings.Repeat("contenido repetido ", 1000)), 0644); err != nil {
		t.Fatal(err)
	}
	gz := filepath.Join(tmpDir, "data.txt.gz")
	makeGz(t, src, gz)
	os.Remove(src)

	pre := filepath.Join(tmpDir, "data.txt")
	if err := os.WriteFile(pre, []byte("datos previos"), 0644); err != nil {
		t.Fatal(err)
	}

	fi, err := os.Stat(gz)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Truncate(gz, fi.Size()*6/10); err != nil {
		t.Fatal(err)
	}

	err = DoDecompress([]string{gz}, DecompressOptions{OutputDir: tmpDir})
	if err == nil {
		t.Fatal("Esperaba error por .gz truncado, no hubo")
	}

	if _, statErr := os.Stat(pre); statErr != nil {
		t.Errorf("La salida preexistente %s no debería borrarse: %v", pre, statErr)
	}
	if _, statErr := os.Stat(gz); statErr != nil {
		t.Errorf("El original %s debería conservarse: %v", gz, statErr)
	}
}

func TestDecompressPartFileHint(t *testing.T) {
	tmp := t.TempDir()
	part := filepath.Join(tmp, "big.tar.gz.part")
	err := decompressFile(part, DecompressOptions{}, nil)
	if err == nil {
		t.Fatal("esperaba error para fragmento .part")
	}
	if !strings.Contains(err.Error(), "cat big.tar.gz.part* > big.tar.gz") {
		t.Fatalf("mensaje debería sugerir concatenar correctamente: %v", err)
	}
}

func TestPipeCmdForLz4UpperExt(t *testing.T) {
	tmp := t.TempDir()
	lz4File := filepath.Join(tmp, "x.tar.LZ4")
	if err := os.WriteFile(lz4File, []byte("dummy"), 0644); err != nil {
		t.Fatal(err)
	}
	cmd, closer := pipeCmdFor(FormatInfo{Tool: "lz4", PipeFlags: "-dc"}, lz4File)
	if closer != nil {
		defer closer.Close()
	}
	for _, a := range cmd.Args {
		if strings.Contains(a, "LZ4") {
			t.Fatalf("lz4 no debe recibir el archivo por nombre (extensión mayúscula): %v", cmd.Args)
		}
	}
	if cmd.Stdin == nil {
		t.Fatal("lz4 debe leer el archivo por stdin (magic), no por extensión")
	}

	gzFile := filepath.Join(tmp, "x.gz")
	if err := os.WriteFile(gzFile, []byte("dummy"), 0644); err != nil {
		t.Fatal(err)
	}
	cmd2, c2 := pipeCmdFor(FormatInfo{Tool: "gzip", PipeFlags: "-dc"}, gzFile)
	if c2 != nil {
		defer c2.Close()
	}
	if cmd2.Stdin != nil {
		t.Fatal("gzip debe recibir el archivo por nombre")
	}
}

func TestDecompressRelativeOutputDir(t *testing.T) {
	if !hasTool("tar") {
		t.Skip("tar no disponible")
	}
	tmpDir := t.TempDir()
	oldWd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chdir(tmpDir); err != nil {
		t.Fatal(err)
	}
	defer os.Chdir(oldWd)

	src := "source.txt"
	if err := os.WriteFile(src, []byte(strings.Repeat("contenido repetido ", 1000)), 0644); err != nil {
		t.Fatal(err)
	}
	makeGz(t, src, "data.txt.gz")
	if err := os.Mkdir("content", 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile("content/a.txt", []byte("aaaa"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := exec.Command("tar", "-cf", "data.tar", "content").Run(); err != nil {
		t.Fatal(err)
	}
	makeGz(t, "data.tar", "data.tar.gz")
	os.Remove("data.tar")

	err = DoDecompress([]string{"data.txt.gz", "data.tar.gz"}, DecompressOptions{OutputDir: "out", KeepOrig: true})
	if err != nil {
		t.Fatalf("DoDecompress con -o relativo = %v", err)
	}

	for _, want := range []string{"out/data.txt", "out/content/a.txt"} {
		if fi, statErr := os.Stat(want); statErr != nil {
			t.Errorf("Salida esperada %s no existe: %v", want, statErr)
		} else if fi.Size() == 0 {
			t.Errorf("Salida %s vacía", want)
		}
	}
}

func TestDecompressLrz(t *testing.T) {
	if !hasTool("lrzip") {
		t.Skip("lrzip no disponible")
	}
	tmpDir := t.TempDir()
	oldWd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chdir(tmpDir); err != nil {
		t.Fatal(err)
	}
	defer os.Chdir(oldWd)

	if err := os.WriteFile("data.txt", []byte(strings.Repeat("contenido lrzip repetido ", 500)), 0644); err != nil {
		t.Fatal(err)
	}
	if err := exec.Command("lrzip", "-f", "data.txt").Run(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat("data.txt.lrz"); err != nil {
		t.Fatal("No se creó data.txt.lrz:", err)
	}

	err = DoDecompress([]string{"data.txt.lrz"}, DecompressOptions{OutputDir: "out", KeepOrig: true})
	if err != nil {
		t.Fatalf("DoDecompress .lrz = %v", err)
	}

	if fi, statErr := os.Stat("out/data.txt"); statErr != nil {
		t.Errorf("Salida esperada out/data.txt no existe: %v", statErr)
	} else if fi.Size() == 0 {
		t.Error("Salida out/data.txt vacía")
	}
}

func TestListArchiveOutputsBz3(t *testing.T) {
	if !hasTool("tar") {
		t.Skip("tar no disponible")
	}
	tmpDir := t.TempDir()
	oldWd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chdir(tmpDir); err != nil {
		t.Fatal(err)
	}
	defer os.Chdir(oldWd)

	if err := os.Mkdir("content", 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile("content/a.txt", []byte("aaaa"), 0644); err != nil {
		t.Fatal(err)
	}

	tests := []struct {
		name    string
		tool    string
		ext     string
		flags   string
	}{
		{"bz3", "bzip3", ".tar.bz3", "bzip3 -dc"},
		{"lrz", "lrzip", ".tar.lrz", "lrzip -d -p 1 -o -"},
		{"br", "brotli", ".tar.br", "brotli -dc"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if !hasTool(tt.tool) {
				t.Skipf("%s no disponible", tt.tool)
			}
			archive := "data" + tt.ext
			if err := exec.Command("tar", "-I", tt.tool, "-cf", archive, "content").Run(); err != nil {
				t.Fatal(err)
			}
			outputs := listArchiveOutputs(archive, "out", FormatInfo{})
			want := filepath.Join("out", "content", "a.txt")
			for _, o := range outputs {
				if o == want {
					return
				}
			}
			t.Errorf("listArchiveOutputs(%s) no incluye %s: %v", archive, want, outputs)
		})
	}
}

func TestDecompressTarCleanupOnError(t *testing.T) {
	if !hasTool("tar") {
		t.Skip("tar no disponible")
	}
	tmpDir := t.TempDir()
	contentDir := filepath.Join(tmpDir, "content")
	if err := os.MkdirAll(contentDir, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(contentDir, "a.txt"), []byte("aaaa"), 0644); err != nil {
		t.Fatal(err)
	}
	big := make([]byte, 2*1024*1024)
	if _, err := rand.Read(big); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(contentDir, "b.bin"), big, 0644); err != nil {
		t.Fatal(err)
	}

	tarPath := filepath.Join(tmpDir, "big.tar")
	cmd := exec.Command("tar", "-cf", tarPath, "content")
	cmd.Dir = tmpDir
	if err := cmd.Run(); err != nil {
		t.Fatal(err)
	}
	os.RemoveAll(contentDir)

	fi, err := os.Stat(tarPath)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Truncate(tarPath, fi.Size()*6/10); err != nil {
		t.Fatal(err)
	}

	err = DoDecompress([]string{tarPath}, DecompressOptions{OutputDir: tmpDir})
	if err == nil {
		t.Fatal("Esperaba error por .tar truncado, no hubo")
	}

	if _, statErr := os.Stat(tarPath); statErr != nil {
		t.Errorf("El original %s debería conservarse: %v", tarPath, statErr)
	}
	if _, statErr := os.Stat(contentDir); !os.IsNotExist(statErr) {
		t.Errorf("La extracción parcial %s debería haberse eliminado", contentDir)
	}
}

func TestDecompressTarKeepOrigNoLeak(t *testing.T) {
	tmpDir := t.TempDir()
	sampleTxt := filepath.Join(tmpDir, "file.txt")
	if err := os.WriteFile(sampleTxt, []byte("contenido a descomprimir"), 0644); err != nil {
		t.Fatal(err)
	}

	tarGzPath := filepath.Join(tmpDir, "sample.tar.gz")
	cmd := exec.Command("tar", "-czf", tarGzPath, "-C", tmpDir, "file.txt")
	if err := cmd.Run(); err != nil {
		t.Fatal(err)
	}
	_ = os.Remove(sampleTxt)

	outDir := filepath.Join(tmpDir, "extracted")
	if err := os.Mkdir(outDir, 0755); err != nil {
		t.Fatal(err)
	}

	opts := DecompressOptions{
		OutputDir: outDir,
		KeepOrig:  true,
	}

	if err := DoDecompress([]string{tarGzPath}, opts); err != nil {
		t.Fatalf("DoDecompress falló: %v", err)
	}

	// El original debe existir
	if _, err := os.Stat(tarGzPath); err != nil {
		t.Errorf("el archivo original %s debería conservarse con KeepOrig=true", tarGzPath)
	}

	// El archivo extraído debe existir
	if _, err := os.Stat(filepath.Join(outDir, "file.txt")); err != nil {
		t.Errorf("el archivo extraído debería existir: %v", err)
	}

	// No debe haber ningún archivo .tar residual en outDir
	entries, err := os.ReadDir(outDir)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if strings.HasSuffix(e.Name(), ".tar") {
			t.Errorf("fuga de archivo temporal detectada: %s aún existe en el directorio de salida", e.Name())
		}
	}
}

func TestDecompressNoForceRejectsExisting(t *testing.T) {
	tmpDir := t.TempDir()
	txtPath := filepath.Join(tmpDir, "data.txt")
	if err := os.WriteFile(txtPath, []byte("compressed content"), 0644); err != nil {
		t.Fatal(err)
	}

	cmd := exec.Command("gzip", "-k", txtPath)
	if err := cmd.Run(); err != nil {
		t.Skip("gzip no disponible")
	}
	gzPath := txtPath + ".gz"

	outDir := filepath.Join(tmpDir, "out")
	if err := os.Mkdir(outDir, 0755); err != nil {
		t.Fatal(err)
	}
	existingOut := filepath.Join(outDir, "data.txt")
	if err := os.WriteFile(existingOut, []byte("pre-existing content"), 0644); err != nil {
		t.Fatal(err)
	}

	opts := DecompressOptions{
		OutputDir: outDir,
		KeepOrig:  true,
		Force:     false,
	}

	err := DoDecompress([]string{gzPath}, opts)
	if err == nil {
		t.Fatalf("se esperaba error al descomprimir sin --force sobre archivo existente")
	}

	// Verificar que el contenido previo no fue sobreescrito
	content, readErr := os.ReadFile(existingOut)
	if readErr != nil {
		t.Fatal(readErr)
	}
	if string(content) != "pre-existing content" {
		t.Errorf("el contenido fue sobreescrito sin --force: %q", string(content))
	}

	// Ahora con Force: true debe sobrescribir
	opts.Force = true
	if err := DoDecompress([]string{gzPath}, opts); err != nil {
		t.Fatalf("falló descompresión con Force=true: %v", err)
	}
	content, _ = os.ReadFile(existingOut)
	if string(content) != "compressed content" {
		t.Errorf("contenido no actualizado con Force=true: %q", string(content))
	}
}

func TestSplitWriterCloseAndCountingWriterCloser(t *testing.T) {
	tmpDir := t.TempDir()
	basePath := filepath.Join(tmpDir, "test.part")
	firstFile, err := os.Create(basePath)
	if err != nil {
		t.Fatal(err)
	}
	defer firstFile.Close()

	sw := newSplitWriter(firstFile, 1, basePath)
	var w io.Writer = sw
	pt := NewProgressTracker(100, 1)
	cw := &countingWriter{w: w, pt: pt}

	closer, ok := interface{}(cw).(io.Closer)
	if !ok {
		t.Fatalf("countingWriter does not implement io.Closer")
	}

	data := make([]byte, 1500*1024)
	if _, err := cw.Write(data); err != nil {
		t.Fatal(err)
	}

	if sw.part < 1 {
		t.Fatalf("expected split to occur, but part is %d", sw.part)
	}

	lastFile := sw.file
	if err := closer.Close(); err != nil {
		t.Fatalf("closer.Close() failed: %v", err)
	}

	if _, err := lastFile.Write([]byte("more")); err == nil {
		t.Errorf("expected lastFile to be closed after Close(), but write succeeded")
	}
}

func TestDecompressReportThreadLimit(t *testing.T) {
	tmpDir := t.TempDir()
	txtFile := filepath.Join(tmpDir, "test.txt")
	if err := os.WriteFile(txtFile, []byte("thread report test data"), 0644); err != nil {
		t.Fatal(err)
	}
	gzFile := filepath.Join(tmpDir, "test.txt.gz")
	makeGz(t, txtFile, gzFile)

	// Test decompressFile with ThreadLimit = 7
	opts := DecompressOptions{
		OutputDir:   filepath.Join(tmpDir, "out"),
		ThreadLimit: 7,
		Force:       true,
		KeepOrig:    true,
	}

	fp := &FileProgress{Name: filepath.Base(gzFile), Size: 100}
	err := decompressFile(gzFile, opts, fp)
	if err != nil {
		t.Fatalf("decompressFile failed: %v", err)
	}

	expectedThreads := 7
	if !hasTool("pigz") {
		expectedThreads = 1
	}
	gotThreads := effectiveThreads(gzFile, opts.ThreadLimit)
	if gotThreads != expectedThreads {
		t.Errorf("effectiveThreads = %d, want %d", gotThreads, expectedThreads)
	}
}

func TestDecompressFileProgressTracking(t *testing.T) {
	tmpDir := t.TempDir()
	txtFile := filepath.Join(tmpDir, "test.txt")
	content := []byte(strings.Repeat("test progress tracking data in decompress\n", 100))
	if err := os.WriteFile(txtFile, content, 0644); err != nil {
		t.Fatal(err)
	}
	gzFile := filepath.Join(tmpDir, "test.txt.gz")
	makeGz(t, txtFile, gzFile)

	fi, err := os.Stat(gzFile)
	if err != nil {
		t.Fatal(err)
	}

	pt := NewProgressTracker(fi.Size(), 1)
	opts := DecompressOptions{
		OutputDir: filepath.Join(tmpDir, "out"),
		Force:     true,
		KeepOrig:  true,
		Progress:  pt,
	}

	fp := &FileProgress{Name: filepath.Base(gzFile), Size: fi.Size()}
	err = decompressFile(gzFile, opts, fp)
	if err != nil {
		t.Fatalf("decompressFile failed: %v", err)
	}

	if fp.Current.Load() != fi.Size() {
		t.Errorf("decompressFile no actualizó fp.Current al tamaño completo: obtenido %d, esperado %d", fp.Current.Load(), fi.Size())
	}
}

func TestDecompressTarProgressTracking(t *testing.T) {
	tmpDir := t.TempDir()
	txtFile := filepath.Join(tmpDir, "sample.txt")
	content := []byte(strings.Repeat("data for tar progress tracking\n", 200))
	if err := os.WriteFile(txtFile, content, 0644); err != nil {
		t.Fatal(err)
	}

	compressOpts := CompressOptions{
		Format:    Gz,
		OutputDir: tmpDir,
		KeepOrig:  true,
	}
	outPaths, err := DoCompress([]string{txtFile}, compressOpts)
	if err != nil || len(outPaths) == 0 {
		t.Fatalf("DoCompress failed: %v", err)
	}
	tarGzFile := outPaths[0]

	fi, err := os.Stat(tarGzFile)
	if err != nil {
		t.Fatal(err)
	}

	pt := NewProgressTracker(fi.Size(), 1)
	opts := DecompressOptions{
		OutputDir: filepath.Join(tmpDir, "out_tar"),
		Force:     true,
		KeepOrig:  true,
		Progress:  pt,
	}

	fp := &FileProgress{Name: filepath.Base(tarGzFile), Size: fi.Size()}
	err = decompressFile(tarGzFile, opts, fp)
	if err != nil {
		t.Fatalf("decompressFile tar.gz failed: %v", err)
	}

	if fp.Current.Load() != fi.Size() {
		t.Errorf("decompressTar no actualizó fp.Current al tamaño completo: obtenido %d, esperado %d", fp.Current.Load(), fi.Size())
	}
}

func TestDecompressRarProgressTracking(t *testing.T) {
	rar := rarBin()
	if !hasTool(rar) {
		t.Skip("rar no disponible")
	}

	tmpDir := t.TempDir()
	txtFile := filepath.Join(tmpDir, "sample.txt")
	content := []byte(strings.Repeat("data for rar progress tracking in decompress\n", 200))
	if err := os.WriteFile(txtFile, content, 0644); err != nil {
		t.Fatal(err)
	}

	rarFile := filepath.Join(tmpDir, "test.rar")
	cmd := exec.Command(rar, "a", "-y", rarFile, txtFile)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("error creando rar: %v, salida: %s", err, string(out))
	}

	fi, err := os.Stat(rarFile)
	if err != nil {
		t.Fatal(err)
	}

	pt := NewProgressTracker(fi.Size(), 1)
	opts := DecompressOptions{
		OutputDir: filepath.Join(tmpDir, "out_rar"),
		Force:     true,
		KeepOrig:  true,
		Progress:  pt,
	}

	fp := &FileProgress{Name: filepath.Base(rarFile), Size: fi.Size()}
	err = decompressFile(rarFile, opts, fp)
	if err != nil {
		t.Fatalf("decompressFile rar failed: %v", err)
	}

	if fp.Current.Load() != fi.Size() {
		t.Errorf("decompressFile rar no actualizó fp.Current al tamaño completo: obtenido %d, esperado %d", fp.Current.Load(), fi.Size())
	}
}


func TestFindDecompressibleFiles(t *testing.T) {
	tmpDir := t.TempDir()

	// Crear archivos de prueba válidos
	validFiles := []string{"archive1.zip", "archive2.tar.gz", "archive3.7z", "data.bz2", "photo.tar.xz"}
	for _, f := range validFiles {
		if err := os.WriteFile(filepath.Join(tmpDir, f), []byte("dummy"), 0644); err != nil {
			t.Fatal(err)
		}
	}

	// Crear archivos que deben ser ignorados
	ignoredFiles := []string{"readme.txt", "script.sh", ".hidden.gz", "archive.tar.gz.part00", "image.png"}
	for _, f := range ignoredFiles {
		if err := os.WriteFile(filepath.Join(tmpDir, f), []byte("dummy"), 0644); err != nil {
			t.Fatal(err)
		}
	}

	// Crear un subdirectorio con nombre de archivo comprimido (debe ser ignorado)
	if err := os.Mkdir(filepath.Join(tmpDir, "subfolder.tar.gz"), 0755); err != nil {
		t.Fatal(err)
	}

	found, err := FindDecompressibleFiles(tmpDir)
	if err != nil {
		t.Fatalf("FindDecompressibleFiles falló: %v", err)
	}

	if len(found) != len(validFiles) {
		t.Fatalf("esperados %d archivos, obtenidos %d: %v", len(validFiles), len(found), found)
	}

	for _, expected := range validFiles {
		expectedPath := filepath.Join(tmpDir, expected)
		matched := false
		for _, f := range found {
			if f == expectedPath || f == expected {
				matched = true
				break
			}
		}
		if !matched {
			t.Errorf("archivo esperado %s no encontrado en %v", expected, found)
		}
	}
}

func TestFindDecompressibleFilesEmpty(t *testing.T) {
	tmpDir := t.TempDir()
	found, err := FindDecompressibleFiles(tmpDir)
	if err != nil {
		t.Fatalf("FindDecompressibleFiles falló en dir vacío: %v", err)
	}
	if len(found) != 0 {
		t.Errorf("esperado 0 archivos en dir vacío, obtenidos: %v", found)
	}
}

func TestPromptDecompressAll(t *testing.T) {
	tests := []struct {
		name      string
		input     string
		files     []string
		wantOK    bool
		wantInOut string
	}{
		{
			name:      "confirmación con s",
			input:     "s\n",
			files:     []string{"file1.zip", "file2.tar.gz"},
			wantOK:    true,
			wantInOut: "¿Desea descomprimir",
		},
		{
			name:      "confirmación con S mayúscula",
			input:     "S\n",
			files:     []string{"file1.zip"},
			wantOK:    true,
			wantInOut: "¿Desea descomprimir",
		},
		{
			name:      "confirmación con si",
			input:     "si\n",
			files:     []string{"file1.zip"},
			wantOK:    true,
			wantInOut: "¿Desea descomprimir",
		},
		{
			name:      "confirmación con y",
			input:     "y\n",
			files:     []string{"file1.zip"},
			wantOK:    true,
			wantInOut: "¿Desea descomprimir",
		},
		{
			name:      "rechazo con n",
			input:     "n\n",
			files:     []string{"file1.zip"},
			wantOK:    false,
			wantInOut: "¿Desea descomprimir",
		},
		{
			name:      "rechazo con enter vacío",
			input:     "\n",
			files:     []string{"file1.zip"},
			wantOK:    false,
			wantInOut: "¿Desea descomprimir",
		},
		{
			name:      "rechazo por EOF",
			input:     "",
			files:     []string{"file1.zip"},
			wantOK:    false,
			wantInOut: "¿Desea descomprimir",
		},
		{
			name:      "sin archivos devuelve false sin preguntar",
			input:     "s\n",
			files:     nil,
			wantOK:    false,
			wantInOut: "",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			in := strings.NewReader(tt.input)
			var out bytes.Buffer
			got, err := PromptDecompressAll(in, &out, tt.files)
			if err != nil {
				t.Fatalf("PromptDecompressAll devolvió error inesperado: %v", err)
			}
			if got != tt.wantOK {
				t.Errorf("PromptDecompressAll() = %v, want %v", got, tt.wantOK)
			}
			if tt.wantInOut != "" && !strings.Contains(out.String(), tt.wantInOut) {
				t.Errorf("salida esperada contenía %q, obtenida: %q", tt.wantInOut, out.String())
			}
		})
	}
}

func TestFindDecompressibleFilesRecursiveAndSplit(t *testing.T) {
	tmpDir := t.TempDir()

	sub1 := filepath.Join(tmpDir, "sub1")
	sub2 := filepath.Join(tmpDir, "sub2", "nested")
	hidden := filepath.Join(tmpDir, ".hidden")
	if err := os.MkdirAll(sub1, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(sub2, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(hidden, 0755); err != nil {
		t.Fatal(err)
	}

	// Archivo en subdirectorio 1
	if err := os.WriteFile(filepath.Join(sub1, "archive.tar.gz"), []byte("dummy"), 0644); err != nil {
		t.Fatal(err)
	}
	// Archivo dividido en subdirectorio 2 (base + partes)
	if err := os.WriteFile(filepath.Join(sub2, "divided.zst"), []byte("dummy base"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(sub2, "divided.zst.part01"), []byte("part 1"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(sub2, "divided.zst.part02"), []byte("part 2"), 0644); err != nil {
		t.Fatal(err)
	}
	// Archivo regular y archivo oculto que deben ignorarse
	if err := os.WriteFile(filepath.Join(sub2, "notes.txt"), []byte("text"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(hidden, "secret.tar.gz"), []byte("dummy"), 0644); err != nil {
		t.Fatal(err)
	}

	found, err := FindDecompressibleFiles(tmpDir)
	if err != nil {
		t.Fatalf("FindDecompressibleFiles falló: %v", err)
	}

	// Debe encontrar sub1/archive.tar.gz y sub2/nested/divided.zst, ignorando las partes .part*
	if len(found) != 2 {
		t.Fatalf("esperados 2 archivos base, obtenidos %d: %v", len(found), found)
	}

	for _, f := range found {
		if strings.Contains(f, ".part") {
			t.Errorf("FindDecompressibleFiles incluyó fragmento .part: %s", f)
		}
		if strings.Contains(f, ".hidden") {
			t.Errorf("FindDecompressibleFiles incluyó directorio oculto: %s", f)
		}
	}
}

func TestDecompressSplitMultiReader(t *testing.T) {
	tmpDir := t.TempDir()
	originalData := []byte("Antigravity MultiReader split decompression test data payload repeated! " + strings.Repeat("ABCDEF1234567890\n", 50))

	// Comprimir datos a gzip
	var compressedBuf bytes.Buffer
	gw := gzip.NewWriter(&compressedBuf)
	if _, err := gw.Write(originalData); err != nil {
		t.Fatal(err)
	}
	if err := gw.Close(); err != nil {
		t.Fatal(err)
	}

	compBytes := compressedBuf.Bytes()
	if len(compBytes) < 30 {
		t.Fatalf("datos comprimidos demasiado pequeños: %d bytes", len(compBytes))
	}

	// Dividir en 3 partes
	chunkSize := len(compBytes) / 3
	part0 := compBytes[:chunkSize]
	part1 := compBytes[chunkSize : chunkSize*2]
	part2 := compBytes[chunkSize*2:]

	basePath := filepath.Join(tmpDir, "split_archive.gz")
	part1Path := basePath + ".part01"
	part2Path := basePath + ".part02"

	if err := os.WriteFile(basePath, part0, 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(part1Path, part1, 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(part2Path, part2, 0644); err != nil {
		t.Fatal(err)
	}

	outDir := filepath.Join(tmpDir, "out")
	opts := DecompressOptions{
		OutputDir: outDir,
		Force:     true,
		KeepOrig:  true,
	}

	err := decompressFile(basePath, opts, nil)
	if err != nil {
		t.Fatalf("decompressFile para archivo dividido falló: %v", err)
	}

	resultFile := filepath.Join(outDir, "split_archive")
	decompressed, err := os.ReadFile(resultFile)
	if err != nil {
		t.Fatalf("no se encontró archivo descomprimido: %v", err)
	}

	if !bytes.Equal(decompressed, originalData) {
		t.Fatalf("los datos descomprimidos no coinciden con el original (esperado %d bytes, obtenido %d bytes)", len(originalData), len(decompressed))
	}
}

func TestDecompressSplitReportPortions(t *testing.T) {
	tmpDir := t.TempDir()
	originalData := []byte("Portions test data " + strings.Repeat("0123456789", 40))

	var compressedBuf bytes.Buffer
	gw := gzip.NewWriter(&compressedBuf)
	gw.Write(originalData)
	gw.Close()

	compBytes := compressedBuf.Bytes()
	mid := len(compBytes) / 2
	part0 := compBytes[:mid]
	part1 := compBytes[mid:]

	basePath := filepath.Join(tmpDir, "portion_archive.gz")
	part1Path := basePath + ".part01"

	if err := os.WriteFile(basePath, part0, 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(part1Path, part1, 0644); err != nil {
		t.Fatal(err)
	}

	oldStderr := os.Stderr
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	os.Stderr = w

	outDir := filepath.Join(tmpDir, "out")
	opts := DecompressOptions{
		OutputDir: outDir,
		Force:     true,
		KeepOrig:  true,
	}

	err = decompressFile(basePath, opts, nil)

	w.Close()
	os.Stderr = oldStderr

	if err != nil {
		t.Fatalf("decompressFile falló: %v", err)
	}

	var buf bytes.Buffer
	io.Copy(&buf, r)
	output := buf.String()

	if !strings.Contains(output, "Porciones:") || !strings.Contains(output, "2 / 2 partes") {
		t.Errorf("reporte de descompresión no contiene 'Porciones:' o '2 / 2 partes': %q", output)
	}
}

func TestDecompressSinglePreservesExtension(t *testing.T) {
	if !hasTool("bzip3") {
		t.Skip("bzip3 no disponible")
	}
	tmpDir := t.TempDir()
	src := filepath.Join(tmpDir, "game.iso")
	originalData := []byte("Antigravity ISO dummy data for decompression test")
	if err := os.WriteFile(src, originalData, 0644); err != nil {
		t.Fatal(err)
	}

	// Comprimir game.iso -> game.iso.bz3
	archive := filepath.Join(tmpDir, "game.iso.bz3")
	cmd := exec.Command("bzip3", "-c", src)
	outFile, err := os.Create(archive)
	if err != nil {
		t.Fatal(err)
	}
	cmd.Stdout = outFile
	if err := cmd.Run(); err != nil {
		outFile.Close()
		t.Fatalf("falló compresión bzip3: %v", err)
	}
	outFile.Close()

	outDir := filepath.Join(tmpDir, "out")
	opts := DecompressOptions{
		OutputDir: outDir,
		Force:     true,
		KeepOrig:  true,
	}

	err = DoDecompress([]string{archive}, opts)
	if err != nil {
		t.Fatalf("DoDecompress falló: %v", err)
	}

	extracted := filepath.Join(outDir, "game.iso")
	data, err := os.ReadFile(extracted)
	if err != nil {
		t.Fatalf("se esperaba que el archivo descomprimido fuese %s pero no se encontró: %v", extracted, err)
	}
	if !bytes.Equal(data, originalData) {
		t.Fatalf("contenido descomprimido no coincide")
	}
}

func TestDecompressAutoDetectIsoExtension(t *testing.T) {
	if !hasTool("bzip3") {
		t.Skip("bzip3 no disponible")
	}
	tmpDir := t.TempDir()

	// Crear archivo simulando imagen ISO 9660:
	// Tamaño >= 32774 bytes, con magic "CD001" en offset 32769 (0x8001)
	isoData := make([]byte, 33000)
	copy(isoData[32769:], []byte("CD001"))

	src := filepath.Join(tmpDir, "legacy_file") // sin extensión
	if err := os.WriteFile(src, isoData, 0644); err != nil {
		t.Fatal(err)
	}

	// Archivo legacy sin extensión comprimido: legacy_game.bz3
	archive := filepath.Join(tmpDir, "legacy_game.bz3")
	cmd := exec.Command("bzip3", "-c", src)
	outFile, err := os.Create(archive)
	if err != nil {
		t.Fatal(err)
	}
	cmd.Stdout = outFile
	if err := cmd.Run(); err != nil {
		outFile.Close()
		t.Fatalf("falló compresión bzip3: %v", err)
	}
	outFile.Close()

	outDir := filepath.Join(tmpDir, "out")
	opts := DecompressOptions{
		OutputDir: outDir,
		Force:     true,
		KeepOrig:  true,
	}

	err = DoDecompress([]string{archive}, opts)
	if err != nil {
		t.Fatalf("DoDecompress falló: %v", err)
	}

	expectedIso := filepath.Join(outDir, "legacy_game.iso")
	if _, err := os.Stat(expectedIso); err != nil {
		t.Errorf("se esperaba que legacy_game fuese renombrado a legacy_game.iso por magic CD001, pero no existe: %v", err)
	}
	unwanted := filepath.Join(outDir, "legacy_game")
	if _, err := os.Stat(unwanted); err == nil {
		t.Errorf("el archivo sin extensión %s no debería existir tras el renombramiento a .iso", unwanted)
	}
}

func TestDecompressRecursivePreservesDirectoryPaths(t *testing.T) {
	tmpDir := t.TempDir()

	// Subdirectorio anidado: dir1/dir2
	nestedDir := filepath.Join(tmpDir, "dir1", "dir2")
	if err := os.MkdirAll(nestedDir, 0755); err != nil {
		t.Fatal(err)
	}

	// Archivo comprimido en dir1/dir2/data.txt.gz
	fileNested := filepath.Join(nestedDir, "data.txt")
	if err := os.WriteFile(fileNested, []byte("nested content"), 0644); err != nil {
		t.Fatal(err)
	}
	archNested := filepath.Join(nestedDir, "data.txt.gz")
	makeGz(t, fileNested, archNested)
	os.Remove(fileNested)

	// Subdirectorio con _parts: dir1/mysplit_parts/part.txt.gz
	partsDir := filepath.Join(tmpDir, "dir1", "mysplit_parts")
	if err := os.MkdirAll(partsDir, 0755); err != nil {
		t.Fatal(err)
	}
	fileParts := filepath.Join(partsDir, "part.txt")
	if err := os.WriteFile(fileParts, []byte("parts content"), 0644); err != nil {
		t.Fatal(err)
	}
	archParts := filepath.Join(partsDir, "part.txt.gz")
	makeGz(t, fileParts, archParts)
	os.Remove(fileParts)

	// Descomprimir con OutputDir: "" (como crush -d sin -o)
	opts := DecompressOptions{
		OutputDir: "",
		Force:     true,
		KeepOrig:  true,
	}

	err := DoDecompress([]string{archNested, archParts}, opts)
	if err != nil {
		t.Fatalf("DoDecompress falló: %v", err)
	}

	// 1. archNested debe extraerse en dir1/dir2/data.txt
	expectedNested := filepath.Join(nestedDir, "data.txt")
	if _, err := os.Stat(expectedNested); err != nil {
		t.Errorf("archivo anidado debería extraerse en %s, pero no existe: %v", expectedNested, err)
	}

	// 2. archParts debe extraerse en dir1/part.txt (padre de mysplit_parts), NO dentro de mysplit_parts/
	expectedParts := filepath.Join(tmpDir, "dir1", "part.txt")
	if _, err := os.Stat(expectedParts); err != nil {
		t.Errorf("archivo en _parts debería extraerse en %s (padre del directorio _parts), pero no existe: %v", expectedParts, err)
	}
	unwantedInParts := filepath.Join(partsDir, "part.txt")
	if _, err := os.Stat(unwantedInParts); err == nil {
		t.Errorf("el archivo no debería estar dentro de _parts: %s", unwantedInParts)
	}
}

func TestDecompressTarNoIntermediateDiskFile(t *testing.T) {
	tmpDir := t.TempDir()
	txtFile := filepath.Join(tmpDir, "payload.txt")
	chunk := []byte(strings.Repeat("Crush streaming pipe decompression test data without temporary tar on disk!\n", 1000))
	f, err := os.Create(txtFile)
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 30; i++ {
		if _, err := f.Write(chunk); err != nil {
			t.Fatal(err)
		}
	}
	f.Close()

	tarGzFile := filepath.Join(tmpDir, "archive.tar.gz")
	cmd := exec.Command("tar", "-czf", tarGzFile, "-C", tmpDir, "payload.txt")
	if err := cmd.Run(); err != nil {
		t.Fatal(err)
	}

	outDir := filepath.Join(tmpDir, "extracted")
	if err := os.MkdirAll(outDir, 0755); err != nil {
		t.Fatal(err)
	}

	fi, err := os.Stat(tarGzFile)
	if err != nil {
		t.Fatal(err)
	}

	pt := NewProgressTracker(fi.Size(), 1)
	opts := DecompressOptions{
		OutputDir: outDir,
		Force:     true,
		KeepOrig:  true,
		Progress:  pt,
	}

	var foundIntermediateTar atomic.Bool
	stopWatcher := make(chan struct{})
	watcherDone := make(chan struct{})

	go func() {
		defer close(watcherDone)
		ticker := time.NewTicker(500 * time.Microsecond)
		defer ticker.Stop()
		for {
			select {
			case <-stopWatcher:
				return
			case <-ticker.C:
				matches, err := filepath.Glob(filepath.Join(outDir, "*.tar"))
				if err == nil && len(matches) > 0 {
					foundIntermediateTar.Store(true)
				}
			}
		}
	}()

	fp := &FileProgress{Name: filepath.Base(tarGzFile), Size: fi.Size()}
	decompErr := decompressFile(tarGzFile, opts, fp)
	close(stopWatcher)
	<-watcherDone

	if decompErr != nil {
		t.Fatalf("decompressFile falló: %v", decompErr)
	}

	if foundIntermediateTar.Load() {
		t.Errorf("decompressTar escribió un archivo .tar intermedio a disco en %s", outDir)
	}

	extractedFile := filepath.Join(outDir, "payload.txt")
	extFi, err := os.Stat(extractedFile)
	if err != nil {
		t.Fatalf("archivo extraído no encontrado: %v", err)
	}

	origFi, _ := os.Stat(txtFile)
	if extFi.Size() != origFi.Size() {
		t.Errorf("tamaño extraído = %d, esperado = %d", extFi.Size(), origFi.Size())
	}
}

func TestDecompressTarCorruptArchive(t *testing.T) {
	tmpDir := t.TempDir()
	corruptTarGz := filepath.Join(tmpDir, "corrupt.tar.gz")
	// Write invalid gzip payload (starts with magic 0x1f 0x8b but corrupted data)
	if err := os.WriteFile(corruptTarGz, []byte("\x1f\x8b\x08\x00\x00\x00\x00\x00\x00\xffcorrupt_data_payload_that_fails_gunzip"), 0644); err != nil {
		t.Fatal(err)
	}

	outDir := filepath.Join(tmpDir, "out")
	opts := DecompressOptions{
		OutputDir: outDir,
		Force:     true,
		KeepOrig:  true,
	}

	err := decompressFile(corruptTarGz, opts, nil)
	if err == nil {
		t.Error("esperaba error al descomprimir tar.gz corrupto, pero no hubo error")
	}

	// Verify no intermediate .tar file is left behind
	matches, _ := filepath.Glob(filepath.Join(outDir, "*.tar"))
	if len(matches) > 0 {
		t.Errorf("se encontraron archivos .tar residuales: %v", matches)
	}
}

func TestDecompressTarSplitStreaming(t *testing.T) {
	tmpDir := t.TempDir()
	txtFile := filepath.Join(tmpDir, "file.txt")
	content := []byte(strings.Repeat("split streaming data block\n", 5000))
	if err := os.WriteFile(txtFile, content, 0644); err != nil {
		t.Fatal(err)
	}

	fullTarGz := filepath.Join(tmpDir, "split_arch.tar.gz")
	cmd := exec.Command("tar", "-czf", fullTarGz, "-C", tmpDir, "file.txt")
	if err := cmd.Run(); err != nil {
		t.Fatal(err)
	}

	gzData, err := os.ReadFile(fullTarGz)
	if err != nil {
		t.Fatal(err)
	}
	_ = os.Remove(fullTarGz)

	mid := len(gzData) / 2
	part00 := filepath.Join(tmpDir, "split_arch.tar.gz")
	part01 := filepath.Join(tmpDir, "split_arch.tar.gz.part01")
	if err := os.WriteFile(part00, gzData[:mid], 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(part01, gzData[mid:], 0644); err != nil {
		t.Fatal(err)
	}

	outDir := filepath.Join(tmpDir, "out_split")
	opts := DecompressOptions{
		OutputDir: outDir,
		Force:     true,
		KeepOrig:  true,
	}

	var foundIntermediateTar atomic.Bool
	stopWatcher := make(chan struct{})
	watcherDone := make(chan struct{})

	go func() {
		defer close(watcherDone)
		ticker := time.NewTicker(500 * time.Microsecond)
		defer ticker.Stop()
		for {
			select {
			case <-stopWatcher:
				return
			case <-ticker.C:
				matches, err := filepath.Glob(filepath.Join(outDir, "*.tar"))
				if err == nil && len(matches) > 0 {
					foundIntermediateTar.Store(true)
				}
			}
		}
	}()

	err = decompressFile(part00, opts, nil)
	close(stopWatcher)
	<-watcherDone

	if err != nil {
		t.Fatalf("descompresión de split tar.gz falló: %v", err)
	}

	if foundIntermediateTar.Load() {
		t.Errorf("se detectó un archivo .tar intermedio durante la descompresión split")
	}

	extractedFile := filepath.Join(outDir, "file.txt")
	gotData, err := os.ReadFile(extractedFile)
	if err != nil {
		t.Fatalf("no se pudo leer archivo extraído: %v", err)
	}
	if !bytes.Equal(gotData, content) {
		t.Errorf("contenido extraído no coincide con el original")
	}
}

func TestDecompressLPTScheduling(t *testing.T) {
	tmpDir := t.TempDir()

	smallFile := filepath.Join(tmpDir, "small.txt")
	mediumFile := filepath.Join(tmpDir, "medium.txt")
	largeFile := filepath.Join(tmpDir, "large.txt")

	if err := os.WriteFile(smallFile, bytes.Repeat([]byte("s"), 500), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(mediumFile, bytes.Repeat([]byte("m"), 20*1024), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(largeFile, bytes.Repeat([]byte("l"), 100*1024), 0644); err != nil {
		t.Fatal(err)
	}

	gzSmall := filepath.Join(tmpDir, "small.txt.gz")
	gzMedium := filepath.Join(tmpDir, "medium.txt.gz")
	gzLarge := filepath.Join(tmpDir, "large.txt.gz")

	makeGz(t, smallFile, gzSmall)
	makeGz(t, mediumFile, gzMedium)
	makeGz(t, largeFile, gzLarge)

	os.Remove(smallFile)
	os.Remove(mediumFile)
	os.Remove(largeFile)

	outDir := filepath.Join(tmpDir, "out")
	pt := NewProgressTracker(0, 0)
	opts := DecompressOptions{
		OutputDir: outDir,
		KeepOrig:  true,
		Force:     true,
		Progress:  pt,
	}

	inputFiles := []string{gzSmall, gzMedium, gzLarge}
	if err := DoDecompress(inputFiles, opts); err != nil {
		t.Fatalf("DoDecompress failed: %v", err)
	}

	if len(pt.files) != 3 {
		t.Fatalf("expected 3 files in pt.files, got %d", len(pt.files))
	}

	wantOrder := []string{"large.txt.gz", "medium.txt.gz", "small.txt.gz"}
	for i, want := range wantOrder {
		if pt.files[i].Name != want {
			t.Errorf("pos %d: file %q, want %q", i, pt.files[i].Name, want)
		}
	}
	if pt.files[0].Size <= pt.files[1].Size || pt.files[1].Size <= pt.files[2].Size {
		t.Errorf("sizes are not strictly descending: [%d, %d, %d]",
			pt.files[0].Size, pt.files[1].Size, pt.files[2].Size)
	}

	for _, name := range []string{"large.txt", "medium.txt", "small.txt"} {
		if _, err := os.Stat(filepath.Join(outDir, name)); err != nil {
			t.Errorf("extracted file %s does not exist: %v", name, err)
		}
	}
}

func TestPasswordProtected7z(t *testing.T) {
	if !hasTool(sevenzBin()) {
		t.Skip("7z no disponible")
	}
	tmpDir := t.TempDir()
	src := filepath.Join(tmpDir, "secret7z.txt")
	secretContent := []byte("top secret data for 7z password test")
	if err := os.WriteFile(src, secretContent, 0644); err != nil {
		t.Fatal(err)
	}

	archive7z := filepath.Join(tmpDir, "archive.7z")
	cmd := exec.Command(sevenzBin(), "a", "-pcorrectPass", "-mhe=on", archive7z, src)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("error creando 7z cifrado: %v, out: %s", err, string(out))
	}

	// Case 1: Correct password
	outDirCorrect := filepath.Join(tmpDir, "out_correct")
	optsCorrect := DecompressOptions{
		OutputDir: outDirCorrect,
		KeepOrig:  true,
		Password:  "correctPass",
	}
	if err := DoDecompress([]string{archive7z}, optsCorrect); err != nil {
		t.Fatalf("DoDecompress con contraseña correcta falló: %v", err)
	}
	extractedData, err := os.ReadFile(filepath.Join(outDirCorrect, "secret7z.txt"))
	if err != nil {
		t.Fatalf("no se pudo leer archivo extraído: %v", err)
	}
	if string(extractedData) != string(secretContent) {
		t.Errorf("contenido extraído no coincide: got %q, want %q", string(extractedData), string(secretContent))
	}

	// Case 2: Wrong password
	outDirWrong := filepath.Join(tmpDir, "out_wrong")
	optsWrong := DecompressOptions{
		OutputDir: outDirWrong,
		KeepOrig:  true,
		Password:  "wrongPass",
	}
	if err := DoDecompress([]string{archive7z}, optsWrong); err == nil {
		t.Errorf("DoDecompress con contraseña incorrecta debería haber fallado")
	}
}

func TestListArchiveOutputsPasswordProtected(t *testing.T) {
	if !hasTool(sevenzBin()) {
		t.Skip("7z no disponible")
	}
	tmpDir := t.TempDir()
	src := filepath.Join(tmpDir, "secret.txt")
	if err := os.WriteFile(src, []byte("data"), 0644); err != nil {
		t.Fatal(err)
	}
	archive7z := filepath.Join(tmpDir, "archive.7z")
	cmd := exec.Command(sevenzBin(), "a", "-psecretpass", "-mhe=on", archive7z, src)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("error creando 7z cifrado: %v, out: %s", err, string(out))
	}

	// Sin password no puede leer cabecera cifrada
	membersNoPass := listArchiveOutputs(archive7z, tmpDir, FormatInfo{Format: SevenZ, Tool: sevenzBin()})
	if len(membersNoPass) != 0 {
		t.Errorf("sin contraseña no debería listar miembros de cabecera cifrada: %v", membersNoPass)
	}

	// Con password devuelve los miembros
	membersWithPass := listArchiveOutputs(archive7z, tmpDir, FormatInfo{Format: SevenZ, Tool: sevenzBin()}, "secretpass")
	if len(membersWithPass) == 0 {
		t.Fatalf("con contraseña debería listar miembros del archivo cifrado")
	}
	expected := filepath.Join(tmpDir, "secret.txt")
	if membersWithPass[0] != expected {
		t.Errorf("esperado %s, obtenido %s", expected, membersWithPass[0])
	}
}

func TestPasswordProtectedZip(t *testing.T) {
	tmpDir := t.TempDir()
	src := filepath.Join(tmpDir, "secretzip.txt")
	secretContent := []byte("confidential zip data password test")
	if err := os.WriteFile(src, secretContent, 0644); err != nil {
		t.Fatal(err)
	}

	archiveZip := filepath.Join(tmpDir, "archive.zip")
	if hasTool(sevenzBin()) {
		cmd := exec.Command(sevenzBin(), "a", "-tzip", "-pzipPass", archiveZip, src)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("error creando zip cifrado: %v, out: %s", err, string(out))
		}
	} else if hasTool("zip") {
		cmd := exec.Command("zip", "-P", "zipPass", archiveZip, src)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("error creando zip cifrado: %v, out: %s", err, string(out))
		}
	} else {
		t.Skip("ni 7z ni zip disponibles")
	}

	// Case 1: Correct password
	outDirCorrect := filepath.Join(tmpDir, "out_correct")
	optsCorrect := DecompressOptions{
		OutputDir: outDirCorrect,
		KeepOrig:  true,
		Password:  "zipPass",
	}
	if err := DoDecompress([]string{archiveZip}, optsCorrect); err != nil {
		t.Fatalf("DoDecompress zip con contraseña correcta falló: %v", err)
	}
	extractedData, err := os.ReadFile(filepath.Join(outDirCorrect, "secretzip.txt"))
	if err != nil {
		t.Fatalf("no se pudo leer archivo extraído: %v", err)
	}
	if string(extractedData) != string(secretContent) {
		t.Errorf("contenido extraído no coincide: got %q, want %q", string(extractedData), string(secretContent))
	}

	// Case 2: Wrong password
	outDirWrong := filepath.Join(tmpDir, "out_wrong")
	optsWrong := DecompressOptions{
		OutputDir: outDirWrong,
		KeepOrig:  true,
		Password:  "wrongZipPass",
	}
	if err := DoDecompress([]string{archiveZip}, optsWrong); err == nil {
		t.Errorf("DoDecompress zip con contraseña incorrecta debería haber fallado")
	}
}

func TestDecompressPasswordWarningOnStream(t *testing.T) {
	tmpDir := t.TempDir()
	src := filepath.Join(tmpDir, "stream.txt")
	content := []byte("stream decompress password warning test")
	if err := os.WriteFile(src, content, 0644); err != nil {
		t.Fatal(err)
	}
	gzFile := filepath.Join(tmpDir, "stream.txt.gz")
	cmd := exec.Command("gzip", "-c", src)
	outF, err := os.Create(gzFile)
	if err != nil {
		t.Fatal(err)
	}
	cmd.Stdout = outF
	if err := cmd.Run(); err != nil {
		outF.Close()
		t.Fatal(err)
	}
	outF.Close()

	outDir := filepath.Join(tmpDir, "out_stream")
	opts := DecompressOptions{
		OutputDir: outDir,
		KeepOrig:  true,
		Password:  "somepass",
	}
	if err := DoDecompress([]string{gzFile}, opts); err != nil {
		t.Fatalf("DoDecompress con password en stream no debe fallar: %v", err)
	}
	extracted, err := os.ReadFile(filepath.Join(outDir, "stream.txt"))
	if err != nil {
		t.Fatalf("no se pudo leer archivo extraído: %v", err)
	}
	if string(extracted) != string(content) {
		t.Errorf("contenido no coincide: got %q, want %q", string(extracted), string(content))
	}
}

func TestDecompressSelectiveFilter(t *testing.T) {
	tmpDir := t.TempDir()
	srcDir := filepath.Join(tmpDir, "src")
	if err := os.MkdirAll(srcDir, 0755); err != nil {
		t.Fatal(err)
	}
	docFile := filepath.Join(srcDir, "doc.txt")
	imgFile := filepath.Join(srcDir, "image.png")
	if err := os.WriteFile(docFile, []byte("document content"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(imgFile, []byte("image content png"), 0644); err != nil {
		t.Fatal(err)
	}

	// 1. Tar archive (.tar.gz)
	tarArchive := filepath.Join(tmpDir, "archive.tar.gz")
	cmd := exec.Command("tar", "-czf", tarArchive, "-C", srcDir, "doc.txt", "image.png")
	if err := cmd.Run(); err != nil {
		t.Fatalf("creando tar.gz de prueba: %v", err)
	}

	tarOutDir := filepath.Join(tmpDir, "out_tar")
	optsTar := DecompressOptions{
		OutputDir: tarOutDir,
		KeepOrig:  true,
		Filter:    "*.txt",
	}
	if err := DoDecompress([]string{tarArchive}, optsTar); err != nil {
		t.Fatalf("DoDecompress tar.gz con filter falló: %v", err)
	}
	if _, err := os.Stat(filepath.Join(tarOutDir, "doc.txt")); err != nil {
		t.Errorf("doc.txt debería haber sido extraído: %v", err)
	}
	if _, err := os.Stat(filepath.Join(tarOutDir, "image.png")); !os.IsNotExist(err) {
		t.Errorf("image.png NO debería haber sido extraído con filter *.txt")
	}

	// 2. Plain Tar archive (.tar)
	plainTarArchive := filepath.Join(tmpDir, "archive.tar")
	cmdPlain := exec.Command("tar", "-cf", plainTarArchive, "-C", srcDir, "doc.txt", "image.png")
	if err := cmdPlain.Run(); err != nil {
		t.Fatalf("creando tar de prueba: %v", err)
	}

	plainTarOutDir := filepath.Join(tmpDir, "out_plain_tar")
	optsPlainTar := DecompressOptions{
		OutputDir: plainTarOutDir,
		KeepOrig:  true,
		Filter:    "*.txt",
	}
	if err := DoDecompress([]string{plainTarArchive}, optsPlainTar); err != nil {
		t.Fatalf("DoDecompress plain tar con filter falló: %v", err)
	}
	if _, err := os.Stat(filepath.Join(plainTarOutDir, "doc.txt")); err != nil {
		t.Errorf("doc.txt debería haber sido extraído en plain tar: %v", err)
	}
	if _, err := os.Stat(filepath.Join(plainTarOutDir, "image.png")); !os.IsNotExist(err) {
		t.Errorf("image.png NO debería haber sido extraído en plain tar con filter *.txt")
	}

	// 3. Zip archive (.zip)
	if hasTool("zip") || hasTool(sevenzBin()) {
		zipArchive := filepath.Join(tmpDir, "archive.zip")
		var cmdZip *exec.Cmd
		if hasTool("zip") {
			cmdZip = exec.Command("zip", "-j", zipArchive, docFile, imgFile)
		} else {
			cmdZip = exec.Command(sevenzBin(), "a", "-tzip", zipArchive, docFile, imgFile)
		}
		if err := cmdZip.Run(); err == nil {
			zipOutDir := filepath.Join(tmpDir, "out_zip")
			optsZip := DecompressOptions{
				OutputDir: zipOutDir,
				KeepOrig:  true,
				Filter:    "*.txt",
			}
			if err := DoDecompress([]string{zipArchive}, optsZip); err != nil {
				t.Fatalf("DoDecompress zip con filter falló: %v", err)
			}
			if _, err := os.Stat(filepath.Join(zipOutDir, "doc.txt")); err != nil {
				t.Errorf("doc.txt debería haber sido extraído de zip: %v", err)
			}
			if _, err := os.Stat(filepath.Join(zipOutDir, "image.png")); !os.IsNotExist(err) {
				t.Errorf("image.png NO debería haber sido extraído de zip con filter *.txt")
			}
		}
	}

	// 4. 7z archive (.7z)
	if hasTool(sevenzBin()) {
		szArchive := filepath.Join(tmpDir, "archive.7z")
		cmd7z := exec.Command(sevenzBin(), "a", szArchive, docFile, imgFile)
		if err := cmd7z.Run(); err == nil {
			szOutDir := filepath.Join(tmpDir, "out_7z")
			opts7z := DecompressOptions{
				OutputDir: szOutDir,
				KeepOrig:  true,
				Filter:    "*.txt",
			}
			if err := DoDecompress([]string{szArchive}, opts7z); err != nil {
				t.Fatalf("DoDecompress 7z con filter falló: %v", err)
			}
			if _, err := os.Stat(filepath.Join(szOutDir, "doc.txt")); err != nil {
				t.Errorf("doc.txt debería haber sido extraído de 7z: %v", err)
			}
			if _, err := os.Stat(filepath.Join(szOutDir, "image.png")); !os.IsNotExist(err) {
				t.Errorf("image.png NO debería haber sido extraído de 7z con filter *.txt")
			}
		}
	}

	// 5. Rar archive (.rar)
	if hasTool("rar") {
		rarArchive := filepath.Join(tmpDir, "archive.rar")
		cmdRar := exec.Command("rar", "a", "-ep", rarArchive, docFile, imgFile)
		if err := cmdRar.Run(); err == nil {
			rarOutDir := filepath.Join(tmpDir, "out_rar")
			optsRar := DecompressOptions{
				OutputDir: rarOutDir,
				KeepOrig:  true,
				Filter:    "*.txt",
			}
			if err := DoDecompress([]string{rarArchive}, optsRar); err != nil {
				t.Fatalf("DoDecompress rar con filter falló: %v", err)
			}
			if _, err := os.Stat(filepath.Join(rarOutDir, "doc.txt")); err != nil {
				t.Errorf("doc.txt debería haber sido extraído de rar: %v", err)
			}
			if _, err := os.Stat(filepath.Join(rarOutDir, "image.png")); !os.IsNotExist(err) {
				t.Errorf("image.png NO debería haber sido extraído de rar con filter *.txt")
			}
		}
	}
}

func TestDecompress_PasswordAutoReuse_Batch(t *testing.T) {
	if !hasTool(sevenzBin()) {
		t.Skip("7z no disponible")
	}

	tmpDir := t.TempDir()
	f1 := filepath.Join(tmpDir, "file1.txt")
	_ = os.WriteFile(f1, []byte("contenido 1"), 0644)
	f2 := filepath.Join(tmpDir, "file2.txt")
	_ = os.WriteFile(f2, []byte("contenido 2"), 0644)

	arch1 := filepath.Join(tmpDir, "arch1.7z")
	arch2 := filepath.Join(tmpDir, "arch2.7z")

	_ = exec.Command(sevenzBin(), "a", "-psharedKey777", "-mhe=on", arch1, f1).Run()
	_ = exec.Command(sevenzBin(), "a", "-psharedKey777", "-mhe=on", arch2, f2).Run()

	passFile := filepath.Join(tmpDir, "passwords.txt")
	pm := NewPasswordManager(passFile)
	promptCalls := 0
	pm.promptFunc = func(file string) (string, error) {
		promptCalls++
		return "sharedKey777", nil
	}

	cleanup := SetPasswordManager(pm)
	defer cleanup()

	outDir := filepath.Join(tmpDir, "out")
	err := DoDecompress([]string{arch1, arch2}, DecompressOptions{OutputDir: outDir, KeepOrig: true})
	if err != nil {
		t.Fatalf("DoDecompress falló: %v", err)
	}

	if promptCalls != 1 {
		t.Errorf("esperaba exactamente 1 llamada al prompt para archivos con misma clave, hubo %d", promptCalls)
	}

	if _, err := os.Stat(filepath.Join(outDir, "file1.txt")); err != nil {
		t.Errorf("file1.txt no fue extraído: %v", err)
	}
	if _, err := os.Stat(filepath.Join(outDir, "file2.txt")); err != nil {
		t.Errorf("file2.txt no fue extraído: %v", err)
	}
}

func TestDecompress_HeterogeneousPasswords_FromRegistry(t *testing.T) {
	if !hasTool(sevenzBin()) {
		t.Skip("7z no disponible")
	}

	tmpDir := t.TempDir()
	f1 := filepath.Join(tmpDir, "fA.txt")
	_ = os.WriteFile(f1, []byte("contenido A"), 0644)
	f2 := filepath.Join(tmpDir, "fB.txt")
	_ = os.WriteFile(f2, []byte("contenido B"), 0644)

	archA := filepath.Join(tmpDir, "archA.7z")
	archB := filepath.Join(tmpDir, "archB.7z")

	_ = exec.Command(sevenzBin(), "a", "-pclaveA", "-mhe=on", archA, f1).Run()
	_ = exec.Command(sevenzBin(), "a", "-pclaveB", "-mhe=on", archB, f2).Run()

	passFile := filepath.Join(tmpDir, "passwords.txt")
	_ = os.WriteFile(passFile, []byte("claveA\nclaveB\n"), 0600)

	pm := NewPasswordManager(passFile)
	pm.promptFunc = func(file string) (string, error) {
		t.Fatal("no debió pedir clave si ambas están en el registro")
		return "", nil
	}

	cleanup := SetPasswordManager(pm)
	defer cleanup()

	outDir := filepath.Join(tmpDir, "out")
	err := DoDecompress([]string{archA, archB}, DecompressOptions{OutputDir: outDir, KeepOrig: true})
	if err != nil {
		t.Fatalf("DoDecompress heterogéneo falló: %v", err)
	}

	if _, err := os.Stat(filepath.Join(outDir, "fA.txt")); err != nil {
		t.Errorf("fA.txt no fue extraído: %v", err)
	}
	if _, err := os.Stat(filepath.Join(outDir, "fB.txt")); err != nil {
		t.Errorf("fB.txt no fue extraído: %v", err)
	}
}

func TestDecompress_SkipPasswordAndContinueBatch(t *testing.T) {
	if !hasTool(sevenzBin()) {
		t.Skip("7z no disponible")
	}

	tmpDir := t.TempDir()
	f1 := filepath.Join(tmpDir, "file_ok.txt")
	_ = os.WriteFile(f1, []byte("ok content"), 0644)
	f2 := filepath.Join(tmpDir, "file_skip.txt")
	_ = os.WriteFile(f2, []byte("skip content"), 0644)

	archOK := filepath.Join(tmpDir, "arch_ok.7z")
	archSkip := filepath.Join(tmpDir, "arch_skip.7z")

	// archOK no tiene clave
	_ = exec.Command(sevenzBin(), "a", archOK, f1).Run()
	// archSkip tiene clave desconocida
	_ = exec.Command(sevenzBin(), "a", "-punknownPass", archSkip, f2).Run()

	passFile := filepath.Join(tmpDir, "passwords.txt")
	pm := NewPasswordManager(passFile)
	pm.promptFunc = func(file string) (string, error) {
		// Presionar Enter -> omitir
		return "", nil
	}

	cleanup := SetPasswordManager(pm)
	defer cleanup()

	outDir := filepath.Join(tmpDir, "out")
	err := DoDecompress([]string{archOK, archSkip}, DecompressOptions{OutputDir: outDir, KeepOrig: true})
	// Debe retornar error por el archivo omitido, pero archOK debió descomprimirse con éxito
	if err == nil {
		t.Fatal("esperaba error indicando que 1 archivo falló/fue omitido")
	}

	// archOK debe haberse extraído correctamente
	if _, statErr := os.Stat(filepath.Join(outDir, "file_ok.txt")); statErr != nil {
		t.Errorf("file_ok.txt debió extraerse a pesar de que el otro archivo fue omitido: %v", statErr)
	}
	// file_skip.txt NO debe haberse extraído
	if _, statErr := os.Stat(filepath.Join(outDir, "file_skip.txt")); !os.IsNotExist(statErr) {
		t.Errorf("file_skip.txt no debió ser extraído")
	}
}

func TestDecompress_DeferredPasswordQueue(t *testing.T) {
	if !hasTool(sevenzBin()) {
		t.Skip("7z no disponible")
	}

	tmpDir := t.TempDir()
	fFree := filepath.Join(tmpDir, "free.txt")
	_ = os.WriteFile(fFree, []byte("contenido libre"), 0644)
	fLocked := filepath.Join(tmpDir, "locked.txt")
	_ = os.WriteFile(fLocked, []byte("contenido bloqueado"), 0644)

	archFree := filepath.Join(tmpDir, "free.7z")
	archLocked := filepath.Join(tmpDir, "locked.7z")

	// archFree: sin clave
	_ = exec.Command(sevenzBin(), "a", archFree, fFree).Run()
	// archLocked: con clave secreta no presente en registro
	_ = exec.Command(sevenzBin(), "a", "-ppassSecret999", "-mhe=on", archLocked, fLocked).Run()

	passFile := filepath.Join(tmpDir, "passwords.txt")
	pm := NewPasswordManager(passFile)

	outDir := filepath.Join(tmpDir, "out")
	freeWasExtractedBeforePrompt := false
	promptCalls := 0

	pm.promptFunc = func(file string) (string, error) {
		promptCalls++
		// En la cola diferida, todos los archivos libres deben haberse descomprimido completamente
		// antes de que se solicite la contraseña de los archivos protegidos.
		if _, err := os.Stat(filepath.Join(outDir, "free.txt")); err == nil {
			freeWasExtractedBeforePrompt = true
		}
		return "passSecret999", nil
	}

	cleanup := SetPasswordManager(pm)
	defer cleanup()

	err := DoDecompress([]string{archFree, archLocked}, DecompressOptions{OutputDir: outDir, KeepOrig: true})
	if err != nil {
		t.Fatalf("DoDecompress con cola diferida falló: %v", err)
	}

	if promptCalls != 1 {
		t.Errorf("esperaba 1 llamada al prompt para locked.7z, hubo %d", promptCalls)
	}
	if !freeWasExtractedBeforePrompt {
		t.Errorf("la cola diferida falló: los archivos sin clave NO se completaron antes de solicitar la contraseña")
	}

	if _, err := os.Stat(filepath.Join(outDir, "free.txt")); err != nil {
		t.Errorf("free.txt no fue extraído: %v", err)
	}
	if _, err := os.Stat(filepath.Join(outDir, "locked.txt")); err != nil {
		t.Errorf("locked.txt no fue extraído: %v", err)
	}
}

func TestDecompressReportExactSizeFromDisk(t *testing.T) {
	tmpDir := t.TempDir()
	origFile := filepath.Join(tmpDir, "exact_test.txt")
	data := []byte(strings.Repeat("Antigravity exact decompression test data! ", 1000)) // ~43 KB
	if err := os.WriteFile(origFile, data, 0644); err != nil {
		t.Fatal(err)
	}

	bz2File := filepath.Join(tmpDir, "exact_test.txt.bz2")
	cmd := exec.Command("bzip2", "-c", origFile)
	outF, err := os.Create(bz2File)
	if err != nil {
		t.Fatal(err)
	}
	cmd.Stdout = outF
	if err := cmd.Run(); err != nil {
		outF.Close()
		t.Fatalf("bzip2 falló: %v", err)
	}
	outF.Close()

	outDir := filepath.Join(tmpDir, "extracted")

	oldStderr := os.Stderr
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	os.Stderr = w

	opts := DecompressOptions{
		OutputDir: outDir,
		Force:     true,
		KeepOrig:  true,
	}
	decompErr := decompressFile(bz2File, opts, nil)

	w.Close()
	os.Stderr = oldStderr

	if decompErr != nil {
		t.Fatalf("decompressFile falló: %v", decompErr)
	}

	var buf bytes.Buffer
	io.Copy(&buf, r)
	reportStr := buf.String()

	expectedSizeStr := FormatSize(int64(len(data)))
	if !strings.Contains(reportStr, "Tamaño Descomprimido:") || !strings.Contains(reportStr, expectedSizeStr) {
		t.Errorf("Reporte no contiene el tamaño exacto del archivo extraído (%s).\nReporte:\n%s", expectedSizeStr, reportStr)
	}
}

func TestDecompressBatchUnifiedReport(t *testing.T) {
	tmpDir := t.TempDir()
	f1 := filepath.Join(tmpDir, "batch1.txt")
	f2 := filepath.Join(tmpDir, "batch2.txt")
	d1 := []byte("Batch test content 1 " + strings.Repeat("ABC", 500))
	d2 := []byte("Batch test content 2 " + strings.Repeat("XYZ", 800))
	os.WriteFile(f1, d1, 0644)
	os.WriteFile(f2, d2, 0644)

	z1 := filepath.Join(tmpDir, "batch1.gz")
	z2 := filepath.Join(tmpDir, "batch2.gz")
	makeGz(t, f1, z1)
	makeGz(t, f2, z2)

	outDir := filepath.Join(tmpDir, "extracted")

	oldStderr := os.Stderr
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	os.Stderr = w

	opts := DecompressOptions{
		OutputDir: outDir,
		Force:     true,
		KeepOrig:  true,
	}
	decompErr := DoDecompress([]string{z1, z2}, opts)

	w.Close()
	os.Stderr = oldStderr

	if decompErr != nil {
		t.Fatalf("DoDecompress falló: %v", decompErr)
	}

	var buf bytes.Buffer
	io.Copy(&buf, r)
	reportStr := buf.String()

	if !strings.Contains(reportStr, "=== Reporte de Descompresión Paralela ===") {
		t.Errorf("Reporte paralelo no fue encontrado.\nSalida:\n%s", reportStr)
	}
	if strings.Contains(reportStr, "=== Reporte de Descompresión ===") {
		t.Errorf("No debe imprimirse reporte individual durante descompresión en lote.\nSalida:\n%s", reportStr)
	}
	totalUncompExpected := FormatSize(int64(len(d1) + len(d2)))
	if !strings.Contains(reportStr, totalUncompExpected) {
		t.Errorf("Reporte paralelo no contiene el tamaño total descomprimido esperado (%s).\nSalida:\n%s", totalUncompExpected, reportStr)
	}
}

func TestDecompressIsoRenameReportMeasurement(t *testing.T) {
	tmpDir := t.TempDir()
	isoFile := filepath.Join(tmpDir, "gameimage")
	// Must be at least 32769 + 5 bytes with CD001 at 32769
	data := make([]byte, 40000)
	copy(data[32769:], []byte("CD001"))
	if err := os.WriteFile(isoFile, data, 0644); err != nil {
		t.Fatal(err)
	}

	bz2File := filepath.Join(tmpDir, "gameimage.bz2")
	cmd := exec.Command("bzip2", "-c", isoFile)
	outF, err := os.Create(bz2File)
	if err != nil {
		t.Fatal(err)
	}
	cmd.Stdout = outF
	if err := cmd.Run(); err != nil {
		outF.Close()
		t.Fatal(err)
	}
	outF.Close()
	_ = os.Remove(isoFile)

	outDir := filepath.Join(tmpDir, "out")

	oldStderr := os.Stderr
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	os.Stderr = w

	opts := DecompressOptions{
		OutputDir: outDir,
		Force:     true,
		KeepOrig:  true,
	}
	err = decompressFile(bz2File, opts, nil)

	w.Close()
	os.Stderr = oldStderr

	if err != nil {
		t.Fatalf("decompressFile falló: %v", err)
	}

	var buf bytes.Buffer
	io.Copy(&buf, r)
	reportStr := buf.String()

	// The file on disk was renamed to gameimage.iso (40000 bytes = 39,1 KiB)
	expectedSize := FormatSize(int64(len(data)))
	if !strings.Contains(reportStr, expectedSize) {
		t.Errorf("Reporte no contiene el tamaño medido del ISO renombrado (%s).\nReporte:\n%s", expectedSize, reportStr)
	}
	if _, statErr := os.Stat(filepath.Join(outDir, "gameimage.iso")); statErr != nil {
		t.Errorf("El archivo no fue renombrado a .iso: %v", statErr)
	}
}

func TestDecompressFile_ZeroByteLegitimateFile(t *testing.T) {
	tmpDir := t.TempDir()
	emptyFile := filepath.Join(tmpDir, "empty.txt")
	if err := os.WriteFile(emptyFile, []byte{}, 0644); err != nil {
		t.Fatal(err)
	}

	gzFile := filepath.Join(tmpDir, "empty.txt.gz")
	makeGz(t, emptyFile, gzFile)
	_ = os.Remove(emptyFile)

	outDir := filepath.Join(tmpDir, "out")

	oldStderr := os.Stderr
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	os.Stderr = w

	opts := DecompressOptions{
		OutputDir: outDir,
		Force:     true,
		KeepOrig:  true,
	}
	err = decompressFile(gzFile, opts, nil)

	w.Close()
	os.Stderr = oldStderr

	if err != nil {
		t.Fatalf("decompressFile falló: %v", err)
	}

	var buf bytes.Buffer
	io.Copy(&buf, r)
	reportStr := buf.String()

	if !strings.Contains(reportStr, "Tamaño Descomprimido:") || !strings.Contains(reportStr, FormatSize(0)) {
		t.Errorf("Reporte para archivo vacío legítimo debe mostrar '%s', obtenido:\n%s", FormatSize(0), reportStr)
	}
}

func TestSelectFeasibleWave(t *testing.T) {
	fileNeeds := map[string]int64{
		"big.tar.gz":   1000,
		"med.tar.gz":   500,
		"small.tar.gz": 200,
	}
	estimator := func(f string) int64 {
		return fileNeeds[f]
	}

	tests := []struct {
		name          string
		pending       []string
		availBytes    int64
		wantWave      []string
		wantRemaining []string
	}{
		{
			name:          "todos caben",
			pending:       []string{"big.tar.gz", "med.tar.gz", "small.tar.gz"},
			availBytes:    2000,
			wantWave:      []string{"big.tar.gz", "med.tar.gz", "small.tar.gz"},
			wantRemaining: nil,
		},
		{
			name:          "solo cabe el primero",
			pending:       []string{"big.tar.gz", "med.tar.gz", "small.tar.gz"},
			availBytes:    1100,
			wantWave:      []string{"big.tar.gz"},
			wantRemaining: []string{"med.tar.gz", "small.tar.gz"},
		},
		{
			name:          "el primero no cabe pero los chicos si",
			pending:       []string{"big.tar.gz", "med.tar.gz", "small.tar.gz"},
			availBytes:    800,
			wantWave:      []string{"med.tar.gz", "small.tar.gz"},
			wantRemaining: []string{"big.tar.gz"},
		},
		{
			name:          "ninguno cabe",
			pending:       []string{"big.tar.gz", "med.tar.gz", "small.tar.gz"},
			availBytes:    100,
			wantWave:      nil,
			wantRemaining: []string{"big.tar.gz", "med.tar.gz", "small.tar.gz"},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			wave, remaining := SelectFeasibleWave(tc.pending, tc.availBytes, estimator)
			if len(wave) != len(tc.wantWave) {
				t.Fatalf("wave len mismatch: got %v, want %v", wave, tc.wantWave)
			}
			for i := range wave {
				if wave[i] != tc.wantWave[i] {
					t.Errorf("wave[%d] mismatch: got %s, want %s", i, wave[i], tc.wantWave[i])
				}
			}
			if len(remaining) != len(tc.wantRemaining) {
				t.Fatalf("remaining len mismatch: got %v, want %v", remaining, tc.wantRemaining)
			}
			for i := range remaining {
				if remaining[i] != tc.wantRemaining[i] {
					t.Errorf("remaining[%d] mismatch: got %s, want %s", i, remaining[i], tc.wantRemaining[i])
				}
			}
		})
	}
}

func TestPromptDecompressAll_CustomDir(t *testing.T) {
	var buf bytes.Buffer
	in := strings.NewReader("s\n")
	files := []string{"foo.zip", "bar.tar.gz"}
	targetDir := filepath.Join(t.TempDir(), "descargas")
	ok, err := PromptDecompressAll(in, &buf, files, targetDir)
	if err != nil || !ok {
		t.Fatalf("PromptDecompressAll falló: ok=%v, err=%v", ok, err)
	}
	out := buf.String()
	expected := "Archivos comprimidos detectados en '" + targetDir + "' (2):"
	if !strings.Contains(out, expected) {
		t.Errorf("Salida no contiene ruta personalizada esperada, obtenido:\n%s", out)
	}
}

func TestDecompress_CapacityAwareWaves_Success(t *testing.T) {
	tmpDir := t.TempDir()

	f1 := filepath.Join(tmpDir, "file1.txt")
	f2 := filepath.Join(tmpDir, "file2.txt")
	os.WriteFile(f1, []byte("contenido del archivo numero uno"), 0644)
	os.WriteFile(f2, []byte("contenido del archivo numero dos"), 0644)

	gz1 := filepath.Join(tmpDir, "file1.txt.gz")
	gz2 := filepath.Join(tmpDir, "file2.txt.gz")
	cmd1 := exec.Command("gzip", "-k", f1)
	if err := cmd1.Run(); err != nil {
		t.Skip("gzip no disponible")
	}
	cmd2 := exec.Command("gzip", "-k", f2)
	_ = cmd2.Run()

	os.Remove(f1)
	os.Remove(f2)

	st1, _ := os.Stat(gz1)
	req1 := estimateFileNeeded(gz1, st1.Size())

	oldAvail := getDiskAvail
	defer func() { getDiskAvail = oldAvail }()
	getDiskAvail = func(dir string) int64 {
		return req1 * 13 / 10
	}

	opts := DecompressOptions{
		OutputDir: tmpDir,
		KeepOrig:  false,
		Force:     true,
	}

	err := DoDecompress([]string{gz1, gz2}, opts)
	if err != nil {
		t.Fatalf("DoDecompress falló: %v", err)
	}

	if _, err := os.Stat(f1); err != nil {
		t.Errorf("file1.txt no fue extraído: %v", err)
	}
	if _, err := os.Stat(f2); err != nil {
		t.Errorf("file2.txt no fue extraído: %v", err)
	}
}

func TestDecompress_CapacityAwareWaves_PartialSkipped(t *testing.T) {
	tmpDir := t.TempDir()

	f1 := filepath.Join(tmpDir, "file1.txt")
	f2 := filepath.Join(tmpDir, "file2.txt")
	os.WriteFile(f1, []byte("archivo uno"), 0644)
	os.WriteFile(f2, []byte("archivo dos con mas contenido para que pese mas"), 0644)

	gz1 := filepath.Join(tmpDir, "file1.txt.gz")
	gz2 := filepath.Join(tmpDir, "file2.txt.gz")
	if err := exec.Command("gzip", "-k", f1).Run(); err != nil {
		t.Skip("gzip no disponible")
	}
	_ = exec.Command("gzip", "-k", f2).Run()

	os.Remove(f1)
	os.Remove(f2)

	st1, _ := os.Stat(gz1)
	req1 := estimateFileNeeded(gz1, st1.Size())

	oldAvail := getDiskAvail
	defer func() { getDiskAvail = oldAvail }()

	calls := 0
	getDiskAvail = func(dir string) int64 {
		calls++
		if calls <= 3 {
			return req1 * 12 / 10
		}
		return 5
	}

	opts := DecompressOptions{
		OutputDir: tmpDir,
		KeepOrig:  false,
		Force:     true,
	}

	err := DoDecompress([]string{gz1, gz2}, opts)
	if err == nil {
		t.Fatalf("DoDecompress debió reportar error de archivos omitidos")
	}
	if !strings.Contains(err.Error(), "omitidos por falta de espacio") {
		t.Errorf("Mensaje de error inesperado: %v", err)
	}

	if _, err := os.Stat(f1); err != nil {
		t.Errorf("file1.txt debió extraerse con éxito: %v", err)
	}
	if _, err := os.Stat(f2); err == nil {
		t.Errorf("file2.txt no debió extraerse porque no había espacio")
	}
}

func TestDecompressResume_AllCompleted(t *testing.T) {
	tmpDir := t.TempDir()
	origFile := filepath.Join(tmpDir, "sample.txt")
	content := []byte("texto de prueba para descompresion con resume")
	if err := os.WriteFile(origFile, content, 0644); err != nil {
		t.Fatal(err)
	}

	// Comprimir para obtener un archivo .gz
	gzFile := filepath.Join(tmpDir, "sample.txt.gz")
	_, err := DoCompress([]string{origFile}, CompressOptions{Format: Gz, OutputDir: tmpDir, KeepOrig: true})
	if err != nil {
		t.Fatalf("DoCompress falló: %v", err)
	}

	outDir := filepath.Join(tmpDir, "out")
	os.MkdirAll(outDir, 0755)

	// Primera descompresión
	dOpts := DecompressOptions{
		OutputDir: outDir,
		KeepOrig:  true,
	}
	if err := DoDecompress([]string{gzFile}, dOpts); err != nil {
		t.Fatalf("Primera descompresión falló: %v", err)
	}

	extractedFile := filepath.Join(outDir, "sample.txt")
	fi, err := os.Stat(extractedFile)
	if err != nil {
		t.Fatalf("Archivo extraído no existe: %v", err)
	}
	modTime := fi.ModTime()

	// Segunda descompresión con Resume: debe omitir y no modificar el archivo
	resumeOpts := dOpts
	resumeOpts.Resume = true
	if err := DoDecompress([]string{gzFile}, resumeOpts); err != nil {
		t.Fatalf("DoDecompress con Resume falló: %v", err)
	}

	fiAfter, err := os.Stat(extractedFile)
	if err != nil {
		t.Fatal(err)
	}
	if !fiAfter.ModTime().Equal(modTime) {
		t.Errorf("sample.txt fue reescrito a pesar de Resume: antes=%v, después=%v", modTime, fiAfter.ModTime())
	}
}

func TestDecompressResume_Incomplete(t *testing.T) {
	tmpDir := t.TempDir()
	origFile := filepath.Join(tmpDir, "data.txt")
	content := []byte("contenido completo de datos importantes que se interrumpio")
	if err := os.WriteFile(origFile, content, 0644); err != nil {
		t.Fatal(err)
	}

	gzFile := filepath.Join(tmpDir, "data.txt.gz")
	_, err := DoCompress([]string{origFile}, CompressOptions{Format: Gz, OutputDir: tmpDir, KeepOrig: true})
	if err != nil {
		t.Fatalf("DoCompress falló: %v", err)
	}

	outDir := filepath.Join(tmpDir, "out")
	os.MkdirAll(outDir, 0755)

	// Simular archivo destino incompleto/truncado (solo 5 bytes)
	extractedFile := filepath.Join(outDir, "data.txt")
	if err := os.WriteFile(extractedFile, []byte("conte"), 0644); err != nil {
		t.Fatal(err)
	}

	// Sin Resume, debe fallar porque ya existe
	noResumeOpts := DecompressOptions{
		OutputDir: outDir,
		KeepOrig:  true,
		Resume:    false,
		Force:     false,
	}
	if err := DoDecompress([]string{gzFile}, noResumeOpts); err == nil {
		t.Errorf("Sin resume debió fallar por colisión de archivo existente")
	}

	// Con Resume, debe reanudar/sobrescribir el archivo incompleto y completarlo
	resumeOpts := DecompressOptions{
		OutputDir: outDir,
		KeepOrig:  true,
		Resume:    true,
	}
	if err := DoDecompress([]string{gzFile}, resumeOpts); err != nil {
		t.Fatalf("DoDecompress con Resume falló en archivo incompleto: %v", err)
	}

	resData, err := os.ReadFile(extractedFile)
	if err != nil {
		t.Fatal(err)
	}
	if string(resData) != string(content) {
		t.Errorf("Contenido extraído no coincide: esperado=%q, obtenido=%q", string(content), string(resData))
	}
}

func TestDecompressResume_TarGzContainer(t *testing.T) {
	tmpDir := t.TempDir()
	d1 := filepath.Join(tmpDir, "folder")
	os.MkdirAll(d1, 0755)
	os.WriteFile(filepath.Join(d1, "f1.txt"), []byte("archivo uno dentro de tar"), 0644)
	os.WriteFile(filepath.Join(d1, "f2.txt"), []byte("archivo dos dentro de tar"), 0644)

	// Comprimir carpeta
	tarGzFile := filepath.Join(tmpDir, "folder.tar.gz")
	cmd := exec.Command("tar", "-czf", tarGzFile, "-C", tmpDir, "folder")
	if err := cmd.Run(); err != nil {
		t.Fatal(err)
	}

	outDir := filepath.Join(tmpDir, "out")
	os.MkdirAll(outDir, 0755)

	// Primera descompresión completa
	dOpts := DecompressOptions{
		OutputDir: outDir,
		KeepOrig:  true,
	}
	if err := DoDecompress([]string{tarGzFile}, dOpts); err != nil {
		t.Fatalf("DoDecompress falló: %v", err)
	}

	// Segunda descompresión con Resume: debe omitir folder.tar.gz
	resumeOpts := dOpts
	resumeOpts.Resume = true
	if err := DoDecompress([]string{tarGzFile}, resumeOpts); err != nil {
		t.Fatalf("DoDecompress con Resume falló: %v", err)
	}
}

func TestDoDecompress_ZeroAvailDiskSpaceFails(t *testing.T) {
	makeGz := func(t *testing.T, dir string) string {
		t.Helper()
		gzPath := filepath.Join(dir, "sample.txt.gz")
		f, err := os.Create(gzPath)
		if err != nil {
			t.Fatal(err)
		}
		gw := gzip.NewWriter(f)
		if _, err := gw.Write(bytes.Repeat([]byte("hello world\n"), 64)); err != nil {
			t.Fatal(err)
		}
		if err := gw.Close(); err != nil {
			t.Fatal(err)
		}
		if err := f.Close(); err != nil {
			t.Fatal(err)
		}
		return gzPath
	}

	t.Run("ZeroAvailFromGetDiskAvail", func(t *testing.T) {
		tmpDir := t.TempDir()
		gzPath := makeGz(t, tmpDir)

		oldAvail := getDiskAvail
		defer func() { getDiskAvail = oldAvail }()
		getDiskAvail = func(dir string) int64 { return 0 }

		err := DoDecompress([]string{gzPath}, DecompressOptions{
			OutputDir: tmpDir,
			KeepOrig:  true,
			Force:     true,
		})
		if err == nil || !strings.Contains(err.Error(), "Espacio insuficiente") {
			t.Fatalf("expected insufficient disk space error when avail==0, got: %v", err)
		}
	})

	t.Run("ZeroAvailFromDfCommand", func(t *testing.T) {
		tmpDir := t.TempDir()
		gzPath := makeGz(t, tmpDir)

		origExec := execCommand
		defer func() { execCommand = origExec }()
		execCommand = func(name string, args ...string) *exec.Cmd {
			if name == "df" {
				return exec.Command("printf", "Avail\n0\n")
			}
			return exec.Command(name, args...)
		}

		err := DoDecompress([]string{gzPath}, DecompressOptions{
			OutputDir: tmpDir,
			KeepOrig:  true,
			Force:     true,
		})
		if err == nil || !strings.Contains(err.Error(), "Espacio insuficiente") {
			t.Fatalf("expected insufficient disk space error when df reports 0, got: %v", err)
		}
	})

	t.Run("FailedDfCommandDegradesGracefully", func(t *testing.T) {
		tmpDir := t.TempDir()
		gzPath := makeGz(t, tmpDir)

		origExec := execCommand
		defer func() { execCommand = origExec }()
		execCommand = func(name string, args ...string) *exec.Cmd {
			if name == "df" {
				return mockExecCommand("df-fail")
			}
			return exec.Command(name, args...)
		}

		err := DoDecompress([]string{gzPath}, DecompressOptions{
			OutputDir: tmpDir,
			KeepOrig:  true,
			Force:     true,
		})
		if err != nil {
			t.Fatalf("expected failed df to degrade gracefully instead of blocking extraction, got: %v", err)
		}
	})
}

func TestResolveOutputs_AllowsDoubleDotsAndBlocksTraversal(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "extract")
	members := []string{
		"foo..bar.txt",
		"sub..dir/nested..1.tar",
		"./clean.txt",
		"../escape.txt",
		"sub/../../etc/passwd",
		"/etc/shadow",
		`..\..\win_escape.txt`,
		"",
		".",
	}

	got := resolveOutputs(members, dir)
	gotSet := make(map[string]bool, len(got))
	for _, p := range got {
		gotSet[p] = true
	}

	wantIncluded := []string{
		filepath.Join(dir, "foo..bar.txt"),
		filepath.Join(dir, "sub..dir", "nested..1.tar"),
		filepath.Join(dir, "clean.txt"),
	}
	for _, w := range wantIncluded {
		if !gotSet[w] {
			t.Errorf("resolveOutputs omitted valid path %q; got=%v", w, got)
		}
	}

	if len(got) != len(wantIncluded) {
		t.Errorf("resolveOutputs allowed unsafe paths: got=%v, want=%v", got, wantIncluded)
	}
}

func TestDecompressSingle_DanglingSymlinkRejectedAndConfinedByOpenRoot(t *testing.T) {
	makeGzWithBytes := func(t *testing.T, path string, payload []byte) {
		t.Helper()
		f, err := os.Create(path)
		if err != nil {
			t.Fatal(err)
		}
		gw := gzip.NewWriter(f)
		if _, err := gw.Write(payload); err != nil {
			t.Fatal(err)
		}
		if err := gw.Close(); err != nil {
			t.Fatal(err)
		}
		if err := f.Close(); err != nil {
			t.Fatal(err)
		}
	}

	t.Run("RejectsDanglingSymlinkNoForce", func(t *testing.T) {
		tmpDir := t.TempDir()
		outDir := filepath.Join(tmpDir, "out")
		outsideDir := filepath.Join(tmpDir, "outside")
		if err := os.MkdirAll(outDir, 0755); err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(outsideDir, 0755); err != nil {
			t.Fatal(err)
		}

		outsideTarget := filepath.Join(outsideDir, "created_via_symlink.txt")
		if err := os.Symlink(outsideTarget, filepath.Join(outDir, "data.txt")); err != nil {
			t.Fatal(err)
		}

		gzPath := filepath.Join(tmpDir, "data.txt.gz")
		makeGzWithBytes(t, gzPath, []byte("evil payload"))

		err := DoDecompress([]string{gzPath}, DecompressOptions{
			OutputDir: outDir,
			KeepOrig:  true,
			Force:     false,
		})
		if err == nil {
			t.Fatalf("expected DoDecompress to reject pre-existing dangling symlink without Force")
		}
		if _, statErr := os.Lstat(outsideTarget); statErr == nil {
			t.Fatalf("dangling symlink target %q was created outside extraction root!", outsideTarget)
		}
	})

	t.Run("RejectsSymlinkEvenWithForce", func(t *testing.T) {
		tmpDir := t.TempDir()
		outDir := filepath.Join(tmpDir, "out")
		outsideDir := filepath.Join(tmpDir, "outside")
		if err := os.MkdirAll(outDir, 0755); err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(outsideDir, 0755); err != nil {
			t.Fatal(err)
		}

		outsideTarget := filepath.Join(outsideDir, "victim.txt")
		if err := os.WriteFile(outsideTarget, []byte("DO NOT OVERWRITE"), 0644); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(outsideTarget, filepath.Join(outDir, "data.txt")); err != nil {
			t.Fatal(err)
		}

		gzPath := filepath.Join(tmpDir, "data.txt.gz")
		makeGzWithBytes(t, gzPath, []byte("overwritten"))

		err := DoDecompress([]string{gzPath}, DecompressOptions{
			OutputDir: outDir,
			KeepOrig:  true,
			Force:     true,
		})
		if err == nil {
			t.Fatalf("expected os.OpenRoot to refuse writing through symlink even with Force=true")
		}
		got, readErr := os.ReadFile(outsideTarget)
		if readErr != nil || string(got) != "DO NOT OVERWRITE" {
			t.Fatalf("outside target modified via symlink: err=%v content=%q", readErr, string(got))
		}
	})

	t.Run("IsoRenameNoForceDoesNotOverwriteExistingIso", func(t *testing.T) {
		tmpDir := t.TempDir()
		outDir := filepath.Join(tmpDir, "out")
		if err := os.MkdirAll(outDir, 0755); err != nil {
			t.Fatal(err)
		}

		existingIso := filepath.Join(outDir, "game.iso")
		if err := os.WriteFile(existingIso, []byte("KEEP EXISTING ISO"), 0644); err != nil {
			t.Fatal(err)
		}

		isoPayload := make([]byte, 34000)
		copy(isoPayload[32769:], "CD001")
		gzPath := filepath.Join(tmpDir, "game.gz")
		makeGzWithBytes(t, gzPath, isoPayload)

		err := DoDecompress([]string{gzPath}, DecompressOptions{
			OutputDir: outDir,
			KeepOrig:  true,
			Force:     false,
		})
		if err != nil {
			t.Fatalf("DoDecompress failed unexpectedly: %v", err)
		}
		got, readErr := os.ReadFile(existingIso)
		if readErr != nil || string(got) != "KEEP EXISTING ISO" {
			t.Fatalf("existing game.iso overwritten without --force: err=%v content=%q", readErr, string(got[:min(len(got), 30)]))
		}
	})
}

func TestIsArchiveFullyExtracted_BlocksTraversalAndSymlinkEscape(t *testing.T) {
	makeZipWithMember := func(t *testing.T, zipPath, memberName string, content []byte) {
		t.Helper()
		f, err := os.Create(zipPath)
		if err != nil {
			t.Fatal(err)
		}
		zw := zip.NewWriter(f)
		w, err := zw.CreateHeader(&zip.FileHeader{Name: memberName, Method: zip.Deflate})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := w.Write(content); err != nil {
			t.Fatal(err)
		}
		if err := zw.Close(); err != nil {
			t.Fatal(err)
		}
		if err := f.Close(); err != nil {
			t.Fatal(err)
		}
	}

	t.Run("RejectsTraversalOutsideDir", func(t *testing.T) {
		tmpDir := t.TempDir()
		outDir := filepath.Join(tmpDir, "a", "b")
		if err := os.MkdirAll(outDir, 0755); err != nil {
			t.Fatal(err)
		}
		payload := []byte("outside content")
		outsideFile := filepath.Join(tmpDir, "outside_resume.txt")
		if err := os.WriteFile(outsideFile, payload, 0644); err != nil {
			t.Fatal(err)
		}

		zipPath := filepath.Join(tmpDir, "traversal.zip")
		makeZipWithMember(t, zipPath, "../../outside_resume.txt", payload)

		if isArchiveFullyExtracted(zipPath, outDir, "") {
			t.Fatalf("isArchiveFullyExtracted escaped extraction dir via ../../outside_resume.txt")
		}
	})

	t.Run("RejectsSymlinkTargetInsideDir", func(t *testing.T) {
		tmpDir := t.TempDir()
		outDir := filepath.Join(tmpDir, "out")
		if err := os.MkdirAll(outDir, 0755); err != nil {
			t.Fatal(err)
		}
		payload := []byte("target bytes")
		outsideFile := filepath.Join(tmpDir, "outside.txt")
		if err := os.WriteFile(outsideFile, payload, 0644); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(outsideFile, filepath.Join(outDir, "legit.txt")); err != nil {
			t.Fatal(err)
		}

		zipPath := filepath.Join(tmpDir, "sym.zip")
		makeZipWithMember(t, zipPath, "legit.txt", payload)

		if isArchiveFullyExtracted(zipPath, outDir, "") {
			t.Fatalf("isArchiveFullyExtracted accepted symlink pointing outside dir as extracted file")
		}
	})
}

func TestExternalExtractors_HardenedArgsAndKeepOldFiles(t *testing.T) {
	containsSlice := func(args []string, want string) bool {
		for _, a := range args {
			if a == want {
				return true
			}
		}
		return false
	}
	indexOfSlice := func(args []string, want string) int {
		for i, a := range args {
			if a == want {
				return i
			}
		}
		return -1
	}

	t.Run("TarPipeUsesKeepOldFilesWithoutForceAndProtectsFilter", func(t *testing.T) {
		tmpDir := t.TempDir()
		tarGz := filepath.Join(tmpDir, "sample.tar.gz")
		_ = os.WriteFile(tarGz, []byte("stub"), 0644)
		outDir := filepath.Join(tmpDir, "out")
		_ = os.MkdirAll(outDir, 0755)

		origExec := execCommand
		defer func() { execCommand = origExec }()
		var tarArgs []string
		execCommand = func(name string, args ...string) *exec.Cmd {
			if name == "tar" {
				tarArgs = append([]string(nil), args...)
				return mockExecCommand("mock-noop")
			}
			if name == "df" {
				return exec.Command(name, args...)
			}
			return mockExecCommand("mock-noop")
		}

		info := FormatInfo{Format: Gz, IsTar: true, Tool: "gzip", PipeFlags: "-dc"}
		if err := decompressTar(tarGz, outDir, info, DecompressOptions{Force: false, Filter: "--checkpoint=1", Progress: &ProgressTracker{}}, nil); err != nil {
			t.Fatalf("decompressTar mock failed: %v", err)
		}
		if !containsSlice(tarArgs, "--keep-old-files") {
			t.Errorf("expected --keep-old-files when !Force && !Resume, got tar args: %v", tarArgs)
		}
		dashIdx := indexOfSlice(tarArgs, "--")
		fltIdx := indexOfSlice(tarArgs, "--checkpoint=1")
		if dashIdx < 0 || fltIdx < 0 || dashIdx >= fltIdx {
			t.Errorf("expected -- before filter arg, got tar args: %v", tarArgs)
		}

		tarArgs = nil
		_ = decompressTar(tarGz, outDir, info, DecompressOptions{Force: true, Progress: &ProgressTracker{}}, nil)
		if containsSlice(tarArgs, "--keep-old-files") {
			t.Errorf("unexpected --keep-old-files with Force=true: %v", tarArgs)
		}

		tarArgs = nil
		_ = decompressTar(tarGz, outDir, info, DecompressOptions{Resume: true, Progress: &ProgressTracker{}}, nil)
		if containsSlice(tarArgs, "--keep-old-files") {
			t.Errorf("unexpected --keep-old-files with Resume=true: %v", tarArgs)
		}
	})

	t.Run("TarRejectsOverwriteExistingFileWithoutForce", func(t *testing.T) {
		if _, err := exec.LookPath("tar"); err != nil {
			t.Skip("tar no disponible")
		}
		tmpDir := t.TempDir()
		srcDir := filepath.Join(tmpDir, "src")
		outDir := filepath.Join(tmpDir, "out")
		_ = os.MkdirAll(srcDir, 0755)
		_ = os.MkdirAll(outDir, 0755)
		_ = os.WriteFile(filepath.Join(srcDir, "hello.txt"), []byte("new-from-tar"), 0644)

		tarGz := filepath.Join(tmpDir, "hello.tar.gz")
		if err := exec.Command("tar", "-czf", tarGz, "-C", srcDir, "hello.txt").Run(); err != nil {
			t.Fatal(err)
		}

		existing := filepath.Join(outDir, "hello.txt")
		_ = os.WriteFile(existing, []byte("keep-original"), 0644)

		err := DoDecompress([]string{tarGz}, DecompressOptions{
			OutputDir: outDir,
			KeepOrig:  true,
			Force:     false,
		})
		if err == nil {
			t.Fatalf("expected DoDecompress on tar.gz without Force to fail instead of overwriting existing file")
		}
		got, _ := os.ReadFile(existing)
		if string(got) != "keep-original" {
			t.Fatalf("existing file overwritten without Force: got %q", string(got))
		}
	})

	t.Run("TarRejectsOverwriteSymlinkWithoutForce", func(t *testing.T) {
		if _, err := exec.LookPath("tar"); err != nil {
			t.Skip("tar no disponible")
		}
		tmpDir := t.TempDir()
		srcDir := filepath.Join(tmpDir, "src")
		outDir := filepath.Join(tmpDir, "out")
		_ = os.MkdirAll(srcDir, 0755)
		_ = os.MkdirAll(outDir, 0755)
		_ = os.WriteFile(filepath.Join(srcDir, "hello.txt"), []byte("from-tar"), 0644)

		tarGz := filepath.Join(tmpDir, "sym.tar.gz")
		if err := exec.Command("tar", "-czf", tarGz, "-C", srcDir, "hello.txt").Run(); err != nil {
			t.Fatal(err)
		}

		outside := filepath.Join(tmpDir, "outside.txt")
		_ = os.WriteFile(outside, []byte("outside-intact"), 0644)
		linkPath := filepath.Join(outDir, "hello.txt")
		if err := os.Symlink(outside, linkPath); err != nil {
			t.Fatal(err)
		}

		err := DoDecompress([]string{tarGz}, DecompressOptions{
			OutputDir: outDir,
			KeepOrig:  true,
			Force:     false,
		})
		if err == nil {
			t.Fatalf("expected DoDecompress on tar.gz without Force to fail on pre-existing symlink")
		}
		if fi, lerr := os.Lstat(linkPath); lerr != nil || fi.Mode()&os.ModeSymlink == 0 {
			t.Fatalf("pre-existing symlink at %q was replaced or removed without Force (lerr=%v)", linkPath, lerr)
		}
		got, _ := os.ReadFile(outside)
		if string(got) != "outside-intact" {
			t.Fatalf("outside target altered: %q", string(got))
		}
	})

	t.Run("ContainersUseDashDashAndExecCommand", func(t *testing.T) {
		tmpDir := t.TempDir()
		origExec := execCommand
		origLook := lookPath
		defer func() {
			execCommand = origExec
			lookPath = origLook
		}()

		var capturedTool string
		var capturedArgs []string
		execCommand = func(name string, args ...string) *exec.Cmd {
			capturedTool = name
			capturedArgs = append([]string(nil), args...)
			return mockExecCommand("mock-noop")
		}

		// Force unzip branch for .zip (no 7z tool)
		lookPath = func(name string) (string, error) {
			if name == "unzip" {
				return "/usr/bin/unzip", nil
			}
			return "", exec.ErrNotFound
		}
		zipFile := "-dash.zip"
		_ = decompressSingle(zipFile, tmpDir, FormatInfo{Format: Zip, Tool: "unzip"}, DecompressOptions{Filter: "-evil.txt"}, nil)
		if capturedTool != "unzip" {
			t.Fatalf("expected unzip via execCommand, got %q", capturedTool)
		}
		if idxDash, idxFile := indexOfSlice(capturedArgs, "--"), indexOfSlice(capturedArgs, "./-dash.zip"); idxDash < 0 || idxFile < 0 || idxDash >= idxFile {
			t.Errorf("unzip args missing -- before ./-dash.zip: %v", capturedArgs)
		}

		// 7z branch
		capturedTool = ""
		capturedArgs = nil
		lookPath = func(name string) (string, error) {
			return "/usr/bin/" + name, nil
		}
		szFile := "-dash.7z"
		_ = decompressSingle(szFile, tmpDir, FormatInfo{Format: SevenZ, Tool: "7z"}, DecompressOptions{Filter: "-evil.txt"}, nil)
		if capturedTool != "7z" {
			t.Fatalf("expected 7z via execCommand, got %q", capturedTool)
		}
		if idxDash, idxFile := indexOfSlice(capturedArgs, "--"), indexOfSlice(capturedArgs, "./-dash.7z"); idxDash < 0 || idxFile < 0 || idxDash >= idxFile {
			t.Errorf("7z args missing -- before ./-dash.7z: %v", capturedArgs)
		}

		// rar branch
		capturedTool = ""
		capturedArgs = nil
		rarFile := "-dash.rar"
		_ = decompressSingle(rarFile, tmpDir, FormatInfo{Format: Rar, Tool: "rar"}, DecompressOptions{Filter: "-evil.txt"}, nil)
		if capturedTool != "rar" {
			t.Fatalf("expected rar via execCommand, got %q", capturedTool)
		}
		if idxDash, idxFile := indexOfSlice(capturedArgs, "--"), indexOfSlice(capturedArgs, "./-dash.rar"); idxDash < 0 || idxFile < 0 || idxDash >= idxFile {
			t.Errorf("rar args missing -- before ./-dash.rar: %v", capturedArgs)
		}

		// listTarMembers + listRarMembers
		capturedArgs = nil
		listTarMembers("-dash.tar")
		if !containsSlice(capturedArgs, "--") || !containsSlice(capturedArgs, "./-dash.tar") {
			t.Errorf("listTarMembers missing -- / safeFlagArg via execCommand: %v", capturedArgs)
		}

		capturedArgs = nil
		listRarMembers("-dash.rar", "")
		if !containsSlice(capturedArgs, "--") || !containsSlice(capturedArgs, "./-dash.rar") {
			t.Errorf("listRarMembers missing -- / safeFlagArg via execCommand: %v", capturedArgs)
		}
	})
}

func TestDecompressFile_TarStreamSinglePass(t *testing.T) {
	if !hasTool("tar") {
		t.Skip("tar no disponible")
	}

	cases := []struct {
		name string
		ext  string
		tool string
	}{
		{name: "tar.xz", ext: ".tar.xz", tool: "xz"},
		{name: "tar.bz2", ext: ".tar.bz2", tool: bzip2Bin()},
		{name: "tar.zst", ext: ".tar.zst", tool: "zstd"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if !hasTool(tc.tool) {
				t.Skipf("%s no disponible", tc.tool)
			}
			tmpDir := t.TempDir()
			srcDir := filepath.Join(tmpDir, "pkg")
			if err := os.MkdirAll(filepath.Join(srcDir, "sub"), 0755); err != nil {
				t.Fatal(err)
			}
			payloadA := []byte(strings.Repeat("single-pass-tar-payload-A\n", 200))
			payloadB := []byte(strings.Repeat("single-pass-tar-payload-B\n", 300))
			if err := os.WriteFile(filepath.Join(srcDir, "a.txt"), payloadA, 0644); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(srcDir, "sub", "b.txt"), payloadB, 0644); err != nil {
				t.Fatal(err)
			}

			rawTar := filepath.Join(tmpDir, "archive.tar")
			if err := exec.Command("tar", "-cf", rawTar, "-C", tmpDir, "pkg").Run(); err != nil {
				t.Fatal(err)
			}
			archivePath := filepath.Join(tmpDir, "archive"+tc.ext)
			outF, err := os.Create(archivePath)
			if err != nil {
				t.Fatal(err)
			}
			compCmd := exec.Command(tc.tool, "-c", rawTar)
			compCmd.Stdout = outF
			if err := compCmd.Run(); err != nil {
				outF.Close()
				t.Fatal(err)
			}
			outF.Close()
			_ = os.Remove(rawTar)
			_ = os.RemoveAll(srcDir)

			outDir := filepath.Join(tmpDir, "out")
			preExistingFile := filepath.Join(outDir, "keep_me.txt")
			if err := os.MkdirAll(outDir, 0755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(preExistingFile, []byte("untouched"), 0644); err != nil {
				t.Fatal(err)
			}

			var decompCalls atomic.Int32
			origExec := execCommand
			defer func() { execCommand = origExec }()
			execCommand = func(name string, args ...string) *exec.Cmd {
				if name == tc.tool {
					for _, a := range args {
						if a == "-dc" || a == "-d" {
							decompCalls.Add(1)
							break
						}
					}
				}
				return origExec(name, args...)
			}

			fp := &FileProgress{Name: filepath.Base(archivePath), Size: 100}
			err = decompressFile(archivePath, DecompressOptions{
				OutputDir: outDir,
				KeepOrig:  true,
				Force:     true,
				Progress:  NewProgressTracker(100, 1),
			}, fp)
			if err != nil {
				t.Fatalf("decompressFile(%s) failed: %v", archivePath, err)
			}

			if got := decompCalls.Load(); got != 1 {
				t.Errorf("expected decompressor %s to be invoked exactly once (single pass), got %d invocations", tc.tool, got)
			}

			wantSize := int64(len(payloadA) + len(payloadB))
			if gotSize := fp.GetUncompressedSize(); gotSize != wantSize {
				t.Errorf("fp.GetUncompressedSize() = %d, want %d", gotSize, wantSize)
			}
			if _, err := os.Stat(preExistingFile); err != nil {
				t.Errorf("pre-existing file removed: %v", err)
			}
		})
	}

	t.Run("TruncatedTarPreservesPreExistingAndCleansNewTopLevel", func(t *testing.T) {
		tmpDir := t.TempDir()
		contentDir := filepath.Join(tmpDir, "content")
		if err := os.MkdirAll(contentDir, 0755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(contentDir, "a.txt"), []byte("aaaa"), 0644); err != nil {
			t.Fatal(err)
		}
		big := make([]byte, 512*1024)
		if _, err := rand.Read(big); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(contentDir, "b.bin"), big, 0644); err != nil {
			t.Fatal(err)
		}

		tarPath := filepath.Join(tmpDir, "trunc.tar")
		cmd := exec.Command("tar", "-cf", tarPath, "content")
		cmd.Dir = tmpDir
		if err := cmd.Run(); err != nil {
			t.Fatal(err)
		}
		_ = os.RemoveAll(contentDir)

		fi, err := os.Stat(tarPath)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.Truncate(tarPath, fi.Size()*6/10); err != nil {
			t.Fatal(err)
		}

		outDir := filepath.Join(tmpDir, "out")
		preDir := filepath.Join(outDir, "pre_existing_dir")
		preFile := filepath.Join(preDir, "keep.txt")
		if err := os.MkdirAll(preDir, 0755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(preFile, []byte("must survive"), 0644); err != nil {
			t.Fatal(err)
		}

		err = DoDecompress([]string{tarPath}, DecompressOptions{OutputDir: outDir, KeepOrig: true})
		if err == nil {
			t.Fatal("expected error for truncated .tar")
		}
		if _, statErr := os.Stat(filepath.Join(outDir, "content")); !os.IsNotExist(statErr) {
			t.Errorf("expected partial extracted dir 'content' to be removed, statErr=%v", statErr)
		}
		if got, readErr := os.ReadFile(preFile); readErr != nil || string(got) != "must survive" {
			t.Errorf("pre-existing dir/file should be preserved: err=%v, got=%q", readErr, string(got))
		}
	})

	t.Run("TarTopLevelTracker_ChunkedAndDeduplicated", func(t *testing.T) {
		tr := newTarTopLevelTracker(nil)
		chunks := []string{
			"rootdir/sub1/a.txt\nroot",
			"dir/sub2/b.txt\n./single.txt\n../escape.txt\n/abs/evil.txt\n",
			"rootdir/sub3/c.txt\nanother/deep/nested/file.go",
		}
		for _, c := range chunks {
			if _, err := tr.Write([]byte(c)); err != nil {
				t.Fatal(err)
			}
		}
		got := tr.Outputs("/out")
		want := []string{
			filepath.Join("/out", "rootdir"),
			filepath.Join("/out", "single.txt"),
			filepath.Join("/out", "another"),
		}
		if len(got) != len(want) {
			t.Fatalf("Outputs() = %v, want %v", got, want)
		}
		for i := range want {
			if got[i] != want[i] {
				t.Errorf("Outputs()[%d] = %q, want %q", i, got[i], want[i])
			}
		}
	})
}

func TestIsArchiveFullyExtracted_StreamsAndStopsEarly(t *testing.T) {
	t.Run("StopsOnFirstMissingMemberFromInfiniteStream", func(t *testing.T) {
		tmpDir := t.TempDir()
		rarPath := filepath.Join(tmpDir, "huge.rar")
		if err := os.WriteFile(rarPath, []byte("Rar!\x1a\x07\x00"), 0644); err != nil {
			t.Fatal(err)
		}
		outDir := filepath.Join(tmpDir, "out")
		if err := os.MkdirAll(outDir, 0755); err != nil {
			t.Fatal(err)
		}

		origExec := execCommand
		origLook := lookPath
		defer func() {
			execCommand = origExec
			lookPath = origLook
		}()
		lookPath = func(name string) (string, error) {
			return "/usr/bin/" + name, nil
		}
		execCommand = func(name string, args ...string) *exec.Cmd {
			return mockExecCommand("mock-producer")
		}

		done := make(chan bool, 1)
		go func() {
			done <- isArchiveFullyExtracted(rarPath, outDir, "")
		}()

		select {
		case ok := <-done:
			if ok {
				t.Fatalf("expected isArchiveFullyExtracted to return false on missing member")
			}
		case <-time.After(1 * time.Second):
			t.Fatalf("isArchiveFullyExtracted buffered entire infinite member stream instead of stopping on first missing member")
		}
	})

	t.Run("EmptyArchiveReturnsFalse", func(t *testing.T) {
		tmpDir := t.TempDir()
		zipPath := filepath.Join(tmpDir, "empty.zip")
		f, err := os.Create(zipPath)
		if err != nil {
			t.Fatal(err)
		}
		zw := zip.NewWriter(f)
		if err := zw.Close(); err != nil {
			t.Fatal(err)
		}
		if err := f.Close(); err != nil {
			t.Fatal(err)
		}
		if isArchiveFullyExtracted(zipPath, tmpDir, "") {
			t.Fatalf("expected false for 0-member archive")
		}
	})
}

func TestDecompressMemoryBudgetsAndCaps(t *testing.T) {
	hasArg := func(args []string, want string) bool {
		for _, a := range args {
			if a == want {
				return true
			}
		}
		return false
	}
	argAfter := func(args []string, flag string) string {
		for i := 0; i+1 < len(args); i++ {
			if args[i] == flag {
				return args[i+1]
			}
		}
		return ""
	}

	t.Run("DecompressStreamUsesMemAndThreadCaps", func(t *testing.T) {
		cases := []struct {
			name     string
			info     FormatInfo
			memMB    int
			wantArgs []string
		}{
			{
				name:     "xz capped to 1 thread and 500MiB memlimit",
				info:     FormatInfo{Format: Xz, Tool: "xz", PipeFlags: "-dc -T0"},
				memMB:    500,
				wantArgs: []string{"-dc", "-T1", "--memlimit-mt-decompress=500MiB"},
			},
			{
				name:     "lrzip capped to 2 threads and -m 12",
				info:     FormatInfo{Format: Lrz, Tool: "lrzip", PipeFlags: "-d -p 32 -o -"},
				memMB:    1200,
				wantArgs: []string{"-d", "-p", "2", "-o", "-", "-m", "12"},
			},
		}

		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				origExec := execCommand
				origMem := getMemLimit
				defer func() {
					execCommand = origExec
					getMemLimit = origMem
				}()
				getMemLimit = func() int { return tc.memMB }

				var gotArgs []string
				execCommand = func(name string, args ...string) *exec.Cmd {
					if name == tc.info.Tool {
						gotArgs = append([]string(nil), args...)
					}
					return mockExecCommand("mock-noop")
				}

				var out bytes.Buffer
				if err := decompressStream(strings.NewReader("data"), &out, tc.info); err != nil {
					t.Fatalf("decompressStream failed: %v", err)
				}
				for _, w := range tc.wantArgs {
					if !hasArg(gotArgs, w) {
						t.Errorf("decompressStream args = %v, missing %q", gotArgs, w)
					}
				}
			})
		}
	})

	t.Run("SingleFileBatchCapsThreadsAndPassesMemLimit", func(t *testing.T) {
		tmpDir := t.TempDir()
		xzFile := filepath.Join(tmpDir, "single.xz")
		if err := os.WriteFile(xzFile, make([]byte, 100*1024*1024), 0644); err != nil {
			t.Fatal(err)
		}
		outDir := filepath.Join(tmpDir, "out")

		origExec := execCommand
		origMem := getMemLimit
		origAvail := getDiskAvail
		defer func() {
			execCommand = origExec
			getMemLimit = origMem
			getDiskAvail = origAvail
		}()
		getMemLimit = func() int { return 700 }
		getDiskAvail = func(string) int64 { return -1 }

		var xzDecompArgs []string
		execCommand = func(name string, args ...string) *exec.Cmd {
			if name == "xz" && hasArg(args, "-dc") {
				xzDecompArgs = append([]string(nil), args...)
			}
			return mockExecCommand("mock-noop")
		}

		s, e := decompressBatch([]string{xzFile}, map[string]int64{xzFile: 100 * 1024 * 1024}, DecompressOptions{
			OutputDir: outDir,
			KeepOrig:  true,
			Force:     true,
			Progress:  NewProgressTracker(100, 1),
		})
		if e != 0 || s != 1 {
			t.Fatalf("decompressBatch returned successes=%d errors=%d", s, e)
		}
		if !hasArg(xzDecompArgs, "-T1") {
			t.Errorf("expected single-file xz in 700MB RAM to cap threads to -T1, got: %v", xzDecompArgs)
		}
		if !hasArg(xzDecompArgs, "--memlimit-mt-decompress=700MiB") {
			t.Errorf("expected single-file xz to pass --memlimit-mt-decompress=700MiB, got: %v", xzDecompArgs)
		}
	})

	t.Run("MultiFileBatchSplitsWorkerBudget", func(t *testing.T) {
		tmpDir := t.TempDir()
		var files []string
		sizes := make(map[string]int64)
		for _, name := range []string{"a.xz", "b.xz", "c.xz", "d.xz"} {
			p := filepath.Join(tmpDir, name)
			if err := os.WriteFile(p, []byte("stub"), 0644); err != nil {
				t.Fatal(err)
			}
			files = append(files, p)
			sizes[p] = 100 * 1024 * 1024
		}
		outDir := filepath.Join(tmpDir, "out")

		origExec := execCommand
		origMem := getMemLimit
		origAvail := getDiskAvail
		defer func() {
			execCommand = origExec
			getMemLimit = origMem
			getDiskAvail = origAvail
		}()
		// 2000 MB across 4 workers -> workerBudget = 500 MB -> 500 < 674 MB/thread for xz -> cap 1 thread & 500MiB limit
		getMemLimit = func() int { return 2000 }
		getDiskAvail = func(string) int64 { return -1 }

		var mu sync.Mutex
		var captured [][]string
		execCommand = func(name string, args ...string) *exec.Cmd {
			if name == "xz" && hasArg(args, "-dc") {
				mu.Lock()
				captured = append(captured, append([]string(nil), args...))
				mu.Unlock()
			}
			return mockExecCommand("mock-noop")
		}

		s, e := decompressBatch(files, sizes, DecompressOptions{
			OutputDir: outDir,
			KeepOrig:  true,
			Force:     true,
			Parallel:  4,
			Progress:  NewProgressTracker(400, 4),
		})
		if e != 0 || s != 4 {
			t.Fatalf("decompressBatch returned successes=%d errors=%d", s, e)
		}
		if len(captured) != 4 {
			t.Fatalf("expected 4 xz invocations, got %d", len(captured))
		}
		for i, args := range captured {
			if !hasArg(args, "-T1") {
				t.Errorf("worker %d expected -T1 under 500MB worker budget, got %v", i, args)
			}
			if !hasArg(args, "--memlimit-mt-decompress=500MiB") {
				t.Errorf("worker %d expected --memlimit-mt-decompress=500MiB, got %v", i, args)
			}
		}
	})

	t.Run("LrzDirectAndPvPassMemFlag", func(t *testing.T) {
		for _, usePv := range []bool{false, true} {
			name := "Direct"
			if usePv {
				name = "WithPv"
			}
			t.Run(name, func(t *testing.T) {
				tmpDir := t.TempDir()
				lrzFile := filepath.Join(tmpDir, "archive.txt.lrz")
				if err := os.WriteFile(lrzFile, []byte("stub"), 0644); err != nil {
					t.Fatal(err)
				}
				outDir := filepath.Join(tmpDir, "out")
				if err := os.MkdirAll(outDir, 0755); err != nil {
					t.Fatal(err)
				}

				origExec := execCommand
				origLook := lookPath
				origMem := getMemLimit
				defer func() {
					execCommand = origExec
					lookPath = origLook
					getMemLimit = origMem
				}()
				getMemLimit = func() int { return 800 }
				lookPath = func(bin string) (string, error) {
					if bin == "pv" && !usePv {
						return "", exec.ErrNotFound
					}
					return "/usr/bin/" + bin, nil
				}

				var lrzArgs []string
				execCommand = func(bin string, args ...string) *exec.Cmd {
					if bin == "lrzip" && hasArg(args, "-d") {
						lrzArgs = append([]string(nil), args...)
					}
					return mockExecCommand("mock-noop")
				}

				opts := DecompressOptions{
					OutputDir:   outDir,
					ThreadLimit: 2,
					Force:       true,
					KeepOrig:    true,
				}
				if !usePv {
					opts.Progress = NewProgressTracker(100, 1)
				}
				info := FormatInfo{Format: Lrz, Tool: "lrzip", PipeFlags: "-d -p 8 -o -"}
				if err := decompressSingle(lrzFile, outDir, info, opts, nil); err != nil {
					t.Fatalf("decompressSingle(.lrz) failed: %v", err)
				}
				if gotM := argAfter(lrzArgs, "-m"); gotM != "8" {
					t.Errorf("expected lrzip -m 8 for 800MB budget, got args: %v", lrzArgs)
				}
				if gotP := argAfter(lrzArgs, "-p"); gotP != "2" {
					t.Errorf("expected lrzip -p 2, got args: %v", lrzArgs)
				}
			})
		}
	})

	t.Run("PipeCmdForWithMemAndPartsWithMemTable", func(t *testing.T) {
		tmpDir := t.TempDir()
		partFile := filepath.Join(tmpDir, "test.tar.xz")
		if err := os.WriteFile(partFile, []byte("stub"), 0644); err != nil {
			t.Fatal(err)
		}

		cases := []struct {
			name     string
			info     FormatInfo
			threads  int
			memMB    int
			wantArgs []string
		}{
			{
				name:     "xz with 256MB budget",
				info:     FormatInfo{Format: Xz, Tool: "xz"},
				threads:  3,
				memMB:    256,
				wantArgs: []string{"-dc", "-T3", "--memlimit-mt-decompress=256MiB"},
			},
			{
				name:     "xz with 32MB budget clamps to 65MiB",
				info:     FormatInfo{Format: Xz, Tool: "xz"},
				threads:  1,
				memMB:    32,
				wantArgs: []string{"-dc", "-T1", "--memlimit-mt-decompress=65MiB"},
			},
			{
				name:     "lrzip with 350MB budget passes -m 3",
				info:     FormatInfo{Format: Lrz, Tool: "lrzip"},
				threads:  2,
				memMB:    350,
				wantArgs: []string{"-d", "-p", "2", "-o", "-", "-m", "3"},
			},
		}

		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				cmd, closer := pipeCmdForWithMem(tc.info, partFile, tc.threads, tc.memMB)
				if closer != nil {
					_ = closer.Close()
				}
				for _, w := range tc.wantArgs {
					if !hasArg(cmd.Args[1:], w) {
						t.Errorf("pipeCmdForWithMem args = %v, missing %q", cmd.Args[1:], w)
					}
				}

				cmdP, closerP, err := pipeCmdForPartsWithMem(tc.info, []string{partFile}, nil, nil, tc.threads, tc.memMB)
				if err != nil {
					t.Fatalf("pipeCmdForPartsWithMem error: %v", err)
				}
				if closerP != nil {
					_ = closerP.Close()
				}
				for _, w := range tc.wantArgs {
					if !hasArg(cmdP.Args[1:], w) {
						t.Errorf("pipeCmdForPartsWithMem args = %v, missing %q", cmdP.Args[1:], w)
					}
				}
			})
		}
	})
}

func TestDecompressContainers_BlocksPreExistingDirSymlinkAndEscapingSymlinks(t *testing.T) {
	t.Run("RejectsPreExistingDirSymlinkForNewFilesAcrossAllContainers", func(t *testing.T) {
		for _, force := range []bool{false, true} {
			modeName := "NoForce"
			if force {
				modeName = "Force"
			}
			t.Run(modeName, func(t *testing.T) {
				tmpDir := t.TempDir()
				srcDir := filepath.Join(tmpDir, "src")
				if err := os.MkdirAll(filepath.Join(srcDir, "sub"), 0755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(srcDir, "sub", "new_pwned.txt"), []byte("PWNED"), 0644); err != nil {
					t.Fatal(err)
				}

				type containerCase struct {
					name       string
					archive    string
					build      func() error
					hideSevenz bool
					skip       bool
				}

				tarGz := filepath.Join(tmpDir, "c.tar.gz")
				zipFile := filepath.Join(tmpDir, "c.zip")
				szFile := filepath.Join(tmpDir, "c.7z")
				rarFile := filepath.Join(tmpDir, "c.rar")

				cases := []containerCase{
					{
						name:    "tar.gz",
						archive: tarGz,
						skip:    !hasTool("tar"),
						build: func() error {
							return exec.Command("tar", "-czf", tarGz, "-C", srcDir, "sub/new_pwned.txt").Run()
						},
					},
					{
						name:    "zip_7z",
						archive: zipFile,
						skip:    !hasTool(sevenzBin()),
						build: func() error {
							f, err := os.Create(zipFile)
							if err != nil {
								return err
							}
							zw := zip.NewWriter(f)
							w, _ := zw.Create("sub/new_pwned.txt")
							_, _ = w.Write([]byte("PWNED"))
							_ = zw.Close()
							return f.Close()
						},
					},
					{
						name:       "zip_unzip",
						archive:    zipFile,
						hideSevenz: true,
						skip:       !hasTool("unzip"),
						build:      func() error { return nil },
					},
					{
						name:    "7z",
						archive: szFile,
						skip:    !hasTool(sevenzBin()),
						build: func() error {
							cmd := exec.Command(sevenzBin(), "a", szFile, "sub/new_pwned.txt")
							cmd.Dir = srcDir
							return cmd.Run()
						},
					},
					{
						name:    "rar",
						archive: rarFile,
						skip:    !hasTool("rar") || rarBin() != "rar",
						build: func() error {
							cmd := exec.Command("rar", "a", rarFile, "sub/new_pwned.txt")
							cmd.Dir = srcDir
							return cmd.Run()
						},
					},
				}

				for _, tc := range cases {
					t.Run(tc.name, func(t *testing.T) {
						if tc.skip {
							t.Skipf("tool unavailable for %s", tc.name)
						}
						if err := tc.build(); err != nil {
							t.Fatalf("build %s failed: %v", tc.name, err)
						}
						if tc.hideSevenz {
							origLook := lookPath
							defer func() { lookPath = origLook }()
							lookPath = func(name string) (string, error) {
								if strings.HasPrefix(name, "7z") {
									return "", exec.ErrNotFound
								}
								return origLook(name)
							}
						}

						outside := t.TempDir()
						outDir := t.TempDir()
						if err := os.Symlink(outside, filepath.Join(outDir, "sub")); err != nil {
							t.Fatal(err)
						}

						err := DoDecompress([]string{tc.archive}, DecompressOptions{
							OutputDir: outDir,
							KeepOrig:  true,
							Force:     force,
						})
						if err == nil {
							t.Fatalf("%s (%s): expected error rejecting pre-existing dir symlink", tc.name, modeName)
						}
						if _, statErr := os.Lstat(filepath.Join(outside, "new_pwned.txt")); statErr == nil {
							t.Fatalf("%s (%s): wrote new_pwned.txt outside extraction root via dir symlink!", tc.name, modeName)
						}
					})
				}
			})
		}
	})

	t.Run("RejectsTraversalMemberUpfrontInZip", func(t *testing.T) {
		tmpDir := t.TempDir()
		zipPath := filepath.Join(tmpDir, "trav.zip")
		f, err := os.Create(zipPath)
		if err != nil {
			t.Fatal(err)
		}
		zw := zip.NewWriter(f)
		w, _ := zw.Create("../escape.txt")
		_, _ = w.Write([]byte("evil"))
		_ = zw.Close()
		_ = f.Close()

		outDir := filepath.Join(tmpDir, "out")
		err = DoDecompress([]string{zipPath}, DecompressOptions{
			OutputDir: outDir,
			KeepOrig:  true,
		})
		if err == nil {
			t.Fatalf("expected DoDecompress to reject ../escape.txt in zip")
		}
		if _, statErr := os.Lstat(filepath.Join(tmpDir, "escape.txt")); statErr == nil {
			t.Fatalf("escape.txt written outside outDir")
		}
		if _, statErr := os.Lstat(filepath.Join(outDir, "escape.txt")); statErr == nil {
			t.Fatalf("traversal zip should be rejected before extracting escape.txt")
		}
	})

	t.Run("BlocksEscapingArchiveSymlinksAndAllowsInRootRelativeSymlink", func(t *testing.T) {
		if !hasTool("tar") {
			t.Skip("tar not available")
		}
		tmpDir := t.TempDir()
		outside := filepath.Join(tmpDir, "outside")
		if err := os.MkdirAll(outside, 0755); err != nil {
			t.Fatal(err)
		}

		// 1. Escaping symlink in .tar -> rejected, symlink not left in outDir
		badTar := filepath.Join(tmpDir, "bad_sym.tar")
		{
			f, _ := os.Create(badTar)
			tw := tar.NewWriter(f)
			_ = tw.WriteHeader(&tar.Header{
				Name:     "evil_link",
				Typeflag: tar.TypeSymlink,
				Linkname: "../../outside",
				Mode:     0777,
			})
			_ = tw.Close()
			_ = f.Close()
		}
		outBad := filepath.Join(tmpDir, "out_bad")
		if err := DoDecompress([]string{badTar}, DecompressOptions{OutputDir: outBad, KeepOrig: true}); err == nil {
			t.Fatalf("expected error for escaping symlink in tar")
		}
		if _, lerr := os.Lstat(filepath.Join(outBad, "evil_link")); lerr == nil {
			t.Fatalf("escaping symlink left behind in outBad")
		}

		// 2. Escaping symlink in .zip -> rejected, symlink not left in outDir
		badZip := filepath.Join(tmpDir, "bad_sym.zip")
		{
			f, _ := os.Create(badZip)
			zw := zip.NewWriter(f)
			h := &zip.FileHeader{Name: "zlink", Method: zip.Deflate}
			h.SetMode(os.ModeSymlink | 0777)
			w, _ := zw.CreateHeader(h)
			_, _ = w.Write([]byte(outside))
			_ = zw.Close()
			_ = f.Close()
		}
		outBadZip := filepath.Join(tmpDir, "out_bad_zip")
		if err := DoDecompress([]string{badZip}, DecompressOptions{OutputDir: outBadZip, KeepOrig: true}); err == nil {
			t.Fatalf("expected error for escaping symlink in zip")
		}
		if _, lerr := os.Lstat(filepath.Join(outBadZip, "zlink")); lerr == nil {
			t.Fatalf("escaping symlink left behind in outBadZip")
		}

		// 3. Valid relative in-root symlink in .tar -> succeeds
		goodTar := filepath.Join(tmpDir, "good_sym.tar")
		{
			f, _ := os.Create(goodTar)
			tw := tar.NewWriter(f)
			_ = tw.WriteHeader(&tar.Header{Name: "sub/", Typeflag: tar.TypeDir, Mode: 0755})
			_ = tw.WriteHeader(&tar.Header{Name: "sub/target.txt", Typeflag: tar.TypeReg, Mode: 0644, Size: 2})
			_, _ = tw.Write([]byte("ok"))
			_ = tw.WriteHeader(&tar.Header{Name: "link", Typeflag: tar.TypeSymlink, Linkname: "sub/target.txt", Mode: 0777})
			_ = tw.Close()
			_ = f.Close()
		}
		outGood := filepath.Join(tmpDir, "out_good")
		if err := DoDecompress([]string{goodTar}, DecompressOptions{OutputDir: outGood, KeepOrig: true}); err != nil {
			t.Fatalf("valid relative in-root symlink in tar failed: %v", err)
		}
		got, err := os.ReadFile(filepath.Join(outGood, "link"))
		if err != nil || string(got) != "ok" {
			t.Errorf("valid in-root symlink unreadable: err=%v got=%q", err, string(got))
		}
	})

	t.Run("RejectsPreExistingFileSymlinkEvenWithForceInContainers", func(t *testing.T) {
		tmpDir := t.TempDir()
		srcDir := filepath.Join(tmpDir, "src")
		if err := os.MkdirAll(srcDir, 0755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(srcDir, "target.txt"), []byte("OVERWRITTEN"), 0644); err != nil {
			t.Fatal(err)
		}

		zipPath := filepath.Join(tmpDir, "file_sym.zip")
		{
			f, _ := os.Create(zipPath)
			zw := zip.NewWriter(f)
			w, _ := zw.Create("target.txt")
			_, _ = w.Write([]byte("OVERWRITTEN"))
			_ = zw.Close()
			_ = f.Close()
		}
		szPath := filepath.Join(tmpDir, "file_sym.7z")
		if hasTool(sevenzBin()) {
			cmd := exec.Command(sevenzBin(), "a", szPath, "target.txt")
			cmd.Dir = srcDir
			if err := cmd.Run(); err != nil {
				t.Fatalf("7z create failed: %v", err)
			}
		}

		for _, tc := range []struct {
			name string
			path string
			skip bool
		}{
			{name: "zip", path: zipPath},
			{name: "7z", path: szPath, skip: !hasTool(sevenzBin())},
		} {
			t.Run(tc.name, func(t *testing.T) {
				if tc.skip {
					t.Skip("7z unavailable")
				}
				outside := filepath.Join(t.TempDir(), "victim.txt")
				if err := os.WriteFile(outside, []byte("SAFE"), 0644); err != nil {
					t.Fatal(err)
				}
				outDir := t.TempDir()
				linkPath := filepath.Join(outDir, "target.txt")
				if err := os.Symlink(outside, linkPath); err != nil {
					t.Fatal(err)
				}

				err := DoDecompress([]string{tc.path}, DecompressOptions{
					OutputDir: outDir,
					KeepOrig:  true,
					Force:     true,
				})
				if err == nil {
					t.Fatalf("%s: expected error rejecting pre-existing file symlink with Force=true", tc.name)
				}
				if fi, lerr := os.Lstat(linkPath); lerr != nil || fi.Mode()&os.ModeSymlink == 0 {
					t.Errorf("%s: pre-existing symlink was altered/removed (lerr=%v)", tc.name, lerr)
				}
				if got, _ := os.ReadFile(outside); string(got) != "SAFE" {
					t.Errorf("%s: outside victim modified: %q", tc.name, string(got))
				}
			})
		}
	})

	t.Run("RejectsInArchiveSymlinkChainUpfront", func(t *testing.T) {
		if !hasTool(sevenzBin()) {
			t.Skip("7z unavailable")
		}
		tmpDir := t.TempDir()
		outside := t.TempDir()

		symSrc := filepath.Join(tmpDir, "symsrc")
		if err := os.MkdirAll(symSrc, 0755); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink("sub_inside", filepath.Join(symSrc, "link")); err != nil {
			t.Fatal(err)
		}
		szChain := filepath.Join(tmpDir, "chain.7z")
		cmd1 := exec.Command(sevenzBin(), "a", "-snl", szChain, "link")
		cmd1.Dir = symSrc
		if out, err := cmd1.CombinedOutput(); err != nil {
			t.Fatalf("7z symlink add failed: %v %s", err, string(out))
		}
		childSrc := filepath.Join(tmpDir, "childsrc")
		if err := os.MkdirAll(filepath.Join(childSrc, "link"), 0755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(childSrc, "link", "pwn.txt"), []byte("PWN"), 0644); err != nil {
			t.Fatal(err)
		}
		cmd2 := exec.Command(sevenzBin(), "a", szChain, "link/pwn.txt")
		cmd2.Dir = childSrc
		if out, err := cmd2.CombinedOutput(); err != nil {
			t.Fatalf("7z child add failed: %v %s", err, string(out))
		}

		outDir := t.TempDir()
		err := decompressFile(szChain, DecompressOptions{
			OutputDir: outDir,
			KeepOrig:  true,
		}, nil)
		if err == nil || !strings.Contains(err.Error(), "symlink") {
			t.Fatalf("expected upfront symlink-chain rejection, got: %v", err)
		}
		if _, lerr := os.Lstat(filepath.Join(outDir, "link")); lerr == nil {
			t.Errorf("archive with symlink chain extracted link before rejecting")
		}
		_ = outside
	})
}

func TestDecompress_HardenedFlagsDiagnosticsOverflowLrzAndSplitWriter(t *testing.T) {
	t.Run("lrz safeFlagArg for -o and -- and uppercase LRZ", func(t *testing.T) {
		tmpDir := t.TempDir()
		oldWd, err := os.Getwd()
		if err != nil {
			t.Fatal(err)
		}
		if err := os.Chdir(tmpDir); err != nil {
			t.Fatal(err)
		}
		defer os.Chdir(oldWd)

		lrzUpper := "-dash.txt.LRZ"
		if err := os.WriteFile(lrzUpper, []byte("stub"), 0644); err != nil {
			t.Fatal(err)
		}

		origExec := execCommand
		origLook := lookPath
		defer func() {
			execCommand = origExec
			lookPath = origLook
		}()
		lookPath = func(name string) (string, error) { return "/usr/bin/" + name, nil }

		var lrzArgs []string
		execCommand = func(name string, args ...string) *exec.Cmd {
			if name == "lrzip" {
				lrzArgs = append([]string(nil), args...)
			}
			return mockExecCommand("mock-noop")
		}

		info := FormatInfo{Format: Lrz, Tool: "lrzip"}
		if err := decompressSingle(lrzUpper, ".", info, DecompressOptions{
			Force:    true,
			Progress: NewProgressTracker(100, 1),
		}, nil); err != nil {
			t.Fatalf("decompressSingle(.LRZ) failed: %v", err)
		}

		gotOut := ""
		for i := 0; i+1 < len(lrzArgs); i++ {
			if lrzArgs[i] == "-o" {
				gotOut = lrzArgs[i+1]
				break
			}
		}
		if gotOut != "./-dash.txt" {
			t.Errorf("lrzip -o arg = %q, want %q (args=%v)", gotOut, "./-dash.txt", lrzArgs)
		}
		if lrzArgs[len(lrzArgs)-1] != "./-dash.txt.LRZ" {
			t.Errorf("lrzip input arg = %q, want %q", lrzArgs[len(lrzArgs)-1], "./-dash.txt.LRZ")
		}
	})

	t.Run("pipeCmdFor missing lz4 sets null stdin and safeFlagArg", func(t *testing.T) {
		cmdLz4, c1 := pipeCmdForWithMem(FormatInfo{Format: Lz4, Tool: "lz4"}, "/nonexistent_crush_lz4_999.lz4", 1, 512)
		if c1 != nil {
			_ = c1.Close()
		}
		if cmdLz4.Stdin == nil {
			t.Errorf("expected pipeCmdForWithMem to set null stdin when lz4 file open fails")
		}

		cmdGz, c2 := pipeCmdForWithMem(FormatInfo{Format: Gz, Tool: "gzip"}, "-dash.gz", 1, 512)
		if c2 != nil {
			_ = c2.Close()
		}
		if cmdGz.Args[len(cmdGz.Args)-1] != "./-dash.gz" {
			t.Errorf("pipeCmdForWithMem arg = %q, want ./-dash.gz", cmdGz.Args[len(cmdGz.Args)-1])
		}
	})

	t.Run("build7zExtractArgs includes -p- when empty and safeFlagArg dir", func(t *testing.T) {
		args := build7zExtractArgs("-in.7z", "-out", DecompressOptions{}, "x")
		hasPMinus, hasSafeOut := false, false
		for _, a := range args {
			if a == "-p-" {
				hasPMinus = true
			}
			if a == "-o./-out" {
				hasSafeOut = true
			}
		}
		if !hasPMinus || !hasSafeOut {
			t.Errorf("build7zExtractArgs = %v, want -p- and -o./-out", args)
		}
	})

	t.Run("estimateFileNeeded avoids int64 overflow", func(t *testing.T) {
		gotHuge := estimateFileNeeded("nonexistent.bin", math.MaxInt64)
		if gotHuge != math.MaxInt64 {
			t.Errorf("estimateFileNeeded(MaxInt64) = %d, want MaxInt64", gotHuge)
		}
		if got := estimateFileNeeded("nonexistent.bin", 100); got != 330 {
			t.Errorf("estimateFileNeeded(100) = %d, want 330", got)
		}
	})

	t.Run("preserves stderr diagnostics with Progress != nil", func(t *testing.T) {
		tmpDir := t.TempDir()
		gzFile := filepath.Join(tmpDir, "bad.gz")
		_ = os.WriteFile(gzFile, []byte("bad"), 0644)

		origExec := execCommand
		defer func() { execCommand = origExec }()
		execCommand = func(name string, args ...string) *exec.Cmd {
			return mockExecCommand("mock-fail-compressor")
		}

		err := decompressSingle(gzFile, tmpDir, FormatInfo{Format: Gz, Tool: "gzip", PipeFlags: "-dc"}, DecompressOptions{
			Force:    true,
			Progress: NewProgressTracker(10, 1),
		}, nil)
		if err == nil || !strings.Contains(err.Error(), "compression stream corrupted") {
			t.Errorf("expected stderr diagnostic in decompressSingle error, got: %v", err)
		}

		tarGz := filepath.Join(tmpDir, "bad.tar.gz")
		_ = os.WriteFile(tarGz, []byte("bad"), 0644)
		errTar := decompressTar(tarGz, tmpDir, FormatInfo{Format: Gz, IsTar: true, Tool: "gzip", PipeFlags: "-dc"}, DecompressOptions{
			Force:    true,
			Progress: NewProgressTracker(10, 1),
		}, nil)
		if errTar == nil || !strings.Contains(errTar.Error(), "compression stream corrupted") {
			t.Errorf("expected stderr diagnostic in decompressTar error, got: %v", errTar)
		}
	})

	t.Run("splitWriter guards non-positive splitSize and clears closed file on Create error", func(t *testing.T) {
		tmpDir := t.TempDir()
		f0, err := os.Create(filepath.Join(tmpDir, "zero.gz"))
		if err != nil {
			t.Fatal(err)
		}
		defer f0.Close()
		sw0 := newSplitWriter(f0, 0, filepath.Join(tmpDir, "zero.gz"))
		if _, err := sw0.Write([]byte("abc")); err == nil {
			t.Errorf("expected error for splitSize <= 0, got nil")
		}

		subDir := filepath.Join(tmpDir, "sub")
		if err := os.MkdirAll(subDir, 0755); err != nil {
			t.Fatal(err)
		}
		base := filepath.Join(subDir, "p.gz")
		f1, err := os.Create(base)
		if err != nil {
			t.Fatal(err)
		}
		sw1 := newSplitWriter(f1, 1, base)
		if err := os.RemoveAll(subDir); err != nil {
			t.Fatal(err)
		}
		payload := make([]byte, 1024*1024+16)
		if _, err := sw1.Write(payload); err == nil {
			t.Fatalf("expected Write to fail when part01 parent dir removed")
		}
		if sw1.file != nil {
			t.Errorf("expected sw1.file to be nil after closing old part and failing os.Create")
		}
	})
}

func stripTestANSI(s string) string {
	var out strings.Builder
	out.Grow(len(s))
	for i := 0; i < len(s); i++ {
		if s[i] == '\x1b' && i+1 < len(s) && s[i+1] == '[' {
			j := i + 2
			for j < len(s) && ((s[j] >= '0' && s[j] <= '9') || s[j] == ';') {
				j++
			}
			if j < len(s) && s[j] == 'm' {
				i = j
				continue
			}
		}
		out.WriteByte(s[i])
	}
	return out.String()
}

func captureDecompressStderr(t *testing.T, fn func() error) (string, error) {
	t.Helper()
	oldStderr := os.Stderr
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	os.Stderr = w

	runErr := fn()

	_ = w.Close()
	os.Stderr = oldStderr

	var buf bytes.Buffer
	_, _ = io.Copy(&buf, r)
	_ = r.Close()
	return stripTestANSI(buf.String()), runErr
}

func TestDecompressLogsShowDestination(t *testing.T) {
	if !hasTool("pigz") && !hasTool("gzip") {
		t.Skip("gzip/pigz tool not available")
	}

	makeSampleGz := func(t *testing.T, srcName, content, gzPath string) string {
		t.Helper()
		srcDir := t.TempDir()
		srcPath := filepath.Join(srcDir, srcName)
		if err := os.WriteFile(srcPath, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
		makeGz(t, srcPath, gzPath)
		return gzPath
	}

	tests := []struct {
		name           string
		setup          func(t *testing.T) ([]string, DecompressOptions, []string)
		wantReportHdr  string
	}{
		{
			name: "single file with explicit OutputDir trailing slash shows cleaned destination in log and report",
			setup: func(t *testing.T) ([]string, DecompressOptions, []string) {
				tmpDir := t.TempDir()
				gz := makeSampleGz(t, "movie.txt", "endgame stream content", filepath.Join(tmpDir, "movie.txt.gz"))
				rawOut := filepath.Join(tmpDir, "Movies", "Avengers Endgame") + string(filepath.Separator)
				cleanOut := filepath.Clean(rawOut)
				want := []string{
					"Descomprimiendo: " + gz + " → " + cleanOut,
					"Destino:               " + cleanOut,
				}
				return []string{gz}, DecompressOptions{OutputDir: rawOut, Force: true, KeepOrig: true}, want
			},
			wantReportHdr: "=== Reporte de Descompresión ===",
		},
		{
			name: "single file without OutputDir inside _parts dir resolves parent destination",
			setup: func(t *testing.T) ([]string, DecompressOptions, []string) {
				tmpDir := t.TempDir()
				partsDir := filepath.Join(tmpDir, "bundle_parts")
				if err := os.MkdirAll(partsDir, 0o755); err != nil {
					t.Fatal(err)
				}
				gz := makeSampleGz(t, "clip.txt", "split parent destination", filepath.Join(partsDir, "clip.txt.gz"))
				cleanOut := filepath.Clean(tmpDir)
				want := []string{
					"Descomprimiendo: " + gz + " → " + cleanOut,
					"Destino:               " + cleanOut,
				}
				return []string{gz}, DecompressOptions{Force: true, KeepOrig: true}, want
			},
			wantReportHdr: "=== Reporte de Descompresión ===",
		},
		{
			name: "parallel batch shows destination in header and parallel report",
			setup: func(t *testing.T) ([]string, DecompressOptions, []string) {
				tmpDir := t.TempDir()
				gz1 := makeSampleGz(t, "one.txt", "first parallel item", filepath.Join(tmpDir, "one.txt.gz"))
				gz2 := makeSampleGz(t, "two.txt", "second parallel item", filepath.Join(tmpDir, "two.txt.gz"))
				outDir := filepath.Join(tmpDir, "dest") + string(filepath.Separator)
				cleanOut := filepath.Clean(outDir)
				want := []string{
					"Descomprimiendo 2 archivo(s) en paralelo...",
					"  Destino: " + cleanOut,
					"Descomprimiendo: " + gz1 + " → " + cleanOut,
					"Descomprimiendo: " + gz2 + " → " + cleanOut,
					"Destino:               " + cleanOut,
				}
				return []string{gz1, gz2}, DecompressOptions{OutputDir: outDir, Force: true, KeepOrig: true}, want
			},
			wantReportHdr: "=== Reporte de Descompresión Paralela ===",
		},
		{
			name: "dry run shows resolved destination",
			setup: func(t *testing.T) ([]string, DecompressOptions, []string) {
				tmpDir := t.TempDir()
				gz := filepath.Join(tmpDir, "preview.rar")
				rawOut := filepath.Join(tmpDir, "Target") + string(filepath.Separator)
				cleanOut := filepath.Clean(rawOut)
				want := []string{
					"[Simulacro] Descomprimiendo: " + gz + " → " + cleanOut,
				}
				return []string{gz}, DecompressOptions{OutputDir: rawOut, DryRun: true}, want
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			files, opts, wants := tt.setup(t)
			output, err := captureDecompressStderr(t, func() error {
				return DoDecompress(files, opts)
			})
			if err != nil {
				t.Fatalf("DoDecompress failed: %v\nOutput:\n%s", err, output)
			}
			if tt.wantReportHdr != "" && !strings.Contains(output, tt.wantReportHdr) {
				t.Errorf("missing report header %q in output:\n%s", tt.wantReportHdr, output)
			}
			for _, w := range wants {
				if !strings.Contains(output, w) {
					t.Errorf("output missing expected substring %q.\nFull output:\n%s", w, output)
				}
			}
		})
	}
}

func TestDecompressProgressShowsDestination(t *testing.T) {
	if !hasTool("pigz") && !hasTool("gzip") {
		t.Skip("gzip/pigz tool not available")
	}

	origW := getTerminalWidth
	defer func() { getTerminalWidth = origW }()
	getTerminalWidth = func() int { return 0 }

	tmpDir := t.TempDir()
	srcPath := filepath.Join(tmpDir, "payload.txt")
	if err := os.WriteFile(srcPath, []byte("live progress destination check"), 0o644); err != nil {
		t.Fatal(err)
	}
	gzPath := filepath.Join(tmpDir, "payload.txt.gz")
	makeGz(t, srcPath, gzPath)

	rawOut := filepath.Join(tmpDir, "Extracted Movies") + string(filepath.Separator)
	cleanOut := filepath.Clean(rawOut)

	var progBuf bytes.Buffer
	pt := NewProgressTracker(100, 1)
	pt.writer = &progBuf
	pt.stderrIsTTY = true

	if err := DoDecompress([]string{gzPath}, DecompressOptions{
		OutputDir: rawOut,
		Force:     true,
		KeepOrig:  true,
		Progress:  pt,
	}); err != nil {
		t.Fatalf("DoDecompress failed: %v", err)
	}

	pt.render()
	rendered := stripTestANSI(progBuf.String())
	if !strings.Contains(rendered, "Destino: "+cleanOut) {
		t.Errorf("live progress screen missing %q.\nRendered:\n%s", "Destino: "+cleanOut, rendered)
	}
}

















