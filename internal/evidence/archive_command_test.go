package evidence

import (
	"strings"
	"testing"
)

func TestArchiveExtractionKey(t *testing.T) {
	for _, group := range [][]string{
		{`Expand-Archive -Path "pkg files.zip" -DestinationPath "reading room"`, `expand-archive -literalpath '.\pkg files.zip' 'reading room' -Force`},
		{`Expand-Archive folder/mail.zip`, `Expand-Archive -LiteralPath folder/mail.zip -DestinationPath mail -Force`, `Expand-Archive folder/mail.zip -Force`, `Expand-Archive -DestinationPath .\mail\ -LiteralPath folder/mail.zip -Force`},
		{`Expand-Archive a.zip -DestinationPath .\`, `Expand-Archive a.zip ./`, `Expand-Archive a.zip .`},
		{`tar -xf a.zip -C out; Expand-Archive b.zip b`, "Expand-Archive './b.zip' b -Force\r\ntar.exe xf a.zip -C ./out"},
		{`tar -xzf backup.tar.gz -C work`}, {`7z x archive.7z -oout`}, {`unzip -o pack.zip -d work`},
	} {
		first := ArchiveExtractionKey(group[0])
		for _, command := range group {
			if !ShellFileWrite(command) || first == "" || ArchiveExtractionKey(command) != first {
				t.Errorf("unexpected extraction identity: %q", command)
			}
		}
	}
	for _, read := range []string{
		"Get-Command Expand-Archive", "tar -tf file.zip", "tar -tvf file.zip", "tar -xOf x.tar",
		"unzip -l data.zip", "unzip -p data.zip name", "7z l files.7z", "echo Expand-Archive data.zip",
		`Write-Output 'Expand-Archive z.zip'`, "tar -xf -", "tar -xf a.tar | tee result",
	} {
		if ArchiveExtractionKey(read) != "" || ShellFileWrite(read) {
			t.Errorf("not a direct extraction: %s", read)
		}
	}
	if ArchiveExtractionKey(`Expand-Archive a.zip -DestinationPath .\`) == ArchiveExtractionKey(`Expand-Archive a.zip`) {
		t.Fatal("explicit current directory treated as implicit subfolder")
	}
	key := ArchiveExtractionKey(`Expand-Archive book.zip "draft  a"`)
	for _, other := range []string{`Expand-Archive book.zip "draft a"`, `Expand-Archive book-v2.zip "draft  a"`,
		`Expand-Archive book.zip "draft  a"; Write-Output done`, strings.Repeat("x", 1<<16)} {
		if ArchiveExtractionKey(other) == key {
			t.Errorf("conflated distinct operations")
		}
	}
}
