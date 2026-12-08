package kobosim

import (
	"database/sql"
	"os"
	"path/filepath"

	_ "modernc.org/sqlite" // KoboReader.sqlite
)

// StockConf is the part of "Kobo eReader.conf" that pairing reads, as stock
// firmware writes it: CRLF line ends and the store's image keys.
const StockConf = "[ApplicationPreferences]\r\nLanguage=en\r\n\r\n[OneStoreServices]\r\naccount_page=https://secure.kobobooks.com/profile\r\n" +
	"api_endpoint=https://storeapi.kobo.com\r\nimage_host=//cdn.kobo.com/book-images/\r\n" +
	"image_url_template=https://cdn.kobo.com/book-images/{ImageId}/{Width}/{Height}/false/image.jpg\r\n\r\n[PowerOptions]\r\nAutoOffMinutes=60\r\n"

// LibraTwoModelID is the Libra 2's model in .kobo/version.
const LibraTwoModelID = "00000000-0000-0000-0000-000000000388"

// MakeVolume writes what a Kobo's USB volume holds for pairing: .kobo/version,
// .kobo/Kobo/Kobo eReader.conf and a KoboReader.sqlite with two store books
// and one sideloaded book.
func MakeVolume(root, serial, firmware string) error {
	if err := os.MkdirAll(filepath.Join(root, ".kobo", "Kobo"), 0o755); err != nil {
		return err
	}
	version := serial + ",4.1.15," + firmware + ",4.1.15,4.1.15," + LibraTwoModelID
	if err := os.WriteFile(filepath.Join(root, ".kobo", "version"), []byte(version), 0o644); err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(root, ".kobo", "Kobo", "Kobo eReader.conf"), []byte(StockConf), 0o644); err != nil {
		return err
	}
	db, err := sql.Open("sqlite", filepath.Join(root, ".kobo", "KoboReader.sqlite"))
	if err != nil {
		return err
	}
	defer db.Close()
	for _, q := range []string{
		`CREATE TABLE content (ContentID TEXT PRIMARY KEY, ContentType TEXT, Title TEXT)`,
		`INSERT INTO content VALUES ('0a1b2c3d-0000-4000-8000-000000000001', '6', 'Store book'),
			('0a1b2c3d-0000-4000-8000-000000000002', '6', 'Store book 2'),
			('file:///mnt/onboard/a.kepub.epub', '6', 'Sideloaded'),
			('0a1b2c3d-0000-4000-8000-000000000001!OEBPS!ch1.xhtml', '9', 'Chapter')`,
	} {
		if _, err := db.Exec(q); err != nil {
			return err
		}
	}
	return nil
}
