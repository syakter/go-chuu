package charts

import (
	"context"
	"image"
	"image/color"
	"image/png"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"testing"

	"github.com/syakter/go-chuu/internal/types"
)

type fakeSource struct {
	albums             []types.Album
	gotUser, gotPeriod string
	gotLimit           int
}

func (f *fakeSource) ChartAlbums(_ context.Context, user, period string, limit int) ([]types.Album, error) {
	f.gotUser, f.gotPeriod, f.gotLimit = user, period, limit
	return f.albums, nil
}

func TestGenerateAlbumChart_FromSource(t *testing.T) {
	cover := image.NewRGBA(image.Rect(0, 0, 10, 10))
	for i := range cover.Pix {
		cover.Pix[i] = 200
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "image/png")
		png.Encode(w, cover)
	}))
	defer srv.Close()

	src := &fakeSource{albums: []types.Album{
		{Artist: "Björk", Name: "Homogenic", Image: srv.URL + "/cover.png"},
		{Artist: "Mastodon", Name: "Leviathan"}, // no cover: grey tile
	}}
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	g := NewGeneratorFromSource(logger, t.TempDir(), src)

	upload, err := g.GenerateAlbumChart(context.Background(), "alice", "7d", 2)
	if err != nil {
		t.Fatal(err)
	}
	if src.gotUser != "alice" || src.gotPeriod != "7d" || src.gotLimit != 4 {
		t.Errorf("source called with (%q, %q, %d), want (alice, 7d, 4)", src.gotUser, src.gotPeriod, src.gotLimit)
	}

	f, err := os.Open(upload.Path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	img, err := png.Decode(f)
	if err != nil {
		t.Fatal(err)
	}
	if b := img.Bounds(); b.Dx() != 600 || b.Dy() != 600 {
		t.Fatalf("chart is %dx%d, want 600x600", b.Dx(), b.Dy())
	}
	// Below the text band, the first tile shows the downloaded cover and the second the grey placeholder.
	if got := color.RGBAModel.Convert(img.At(150, 200)).(color.RGBA); got.R != 200 {
		t.Errorf("first tile pixel = %v, want the cover's colour", got)
	}
	if got := color.RGBAModel.Convert(img.At(450, 200)).(color.RGBA); got.R != 76 {
		t.Errorf("second tile pixel = %v, want the grey placeholder", got)
	}
}
