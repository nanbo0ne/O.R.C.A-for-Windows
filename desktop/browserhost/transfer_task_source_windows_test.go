//go:build windows

package browserhost

import (
	"context"
	"testing"
)

func TestUploadPreparationReportsTaskBeforeCapture(t *testing.T) {
	h, events := newCleanupHost(t, nil, nil)
	for _, creator := range []string{"original-task", ""} {
		err := h.call(t.Context(), func() error {
			// This tab is deliberately NOT registered. The asynchronous capture
			// fails at tab lookup without opening a WebView or contacting CDP.
			tab := &nativeTab{id: "missing", document: "doc", generation: 7}
			if creator != "" {
				tab.bindAction(WithTaskID(t.Context(), creator))
			}
			h.fileChooserOpened(tab, &tabUploads{ready: true}, `{"frameId":"frame","backendNodeId":1}`)
			tab.bindAction(WithTaskID(t.Context(), "replacement"))
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
		if creator != "" {
			e := nextCleanupEvent(t, events)
			if e.TaskID != creator || e.Upload == nil || e.Upload.TaskID != creator || e.Upload.Status != "preparing" || e.Upload.RequiresApproval {
				t.Fatalf("missing task preparation or premature approval: %+v", e.Upload)
			}
		}
		e := nextCleanupEvent(t, events)
		if e.TaskID != creator || e.Upload == nil || e.Upload.TaskID != creator || e.Upload.Status != "failed" || e.Upload.RequiresApproval {
			t.Fatalf("capture failure changed owner or exposed an approval: %+v", e.Upload)
		}
	}
}

func TestTransferSnapshotsKeepCreatorAcrossLeaseChange(t *testing.T) {
	var downloads []*nativeTransfer
	var uploads []*nativeUpload
	// The synthetic tab already has a different active lease when we read it.
	creators := []string{"", "original-task"}
	for _, creator := range creators {
		id := "request-" + creator
		downloads = append(downloads, &nativeTransfer{
			source: Event{Kind: "download", TabID: "tab", TaskID: creator},
			data:   Download{ID: id, TabID: "tab", Status: "pending", RequiresApproval: true},
		})
		ctx, cancel := context.WithCancel(t.Context())
		t.Cleanup(cancel)
		uploads = append(uploads, &nativeUpload{
			source: Event{Kind: "upload", TabID: "tab", TaskID: creator},
			data:   Upload{ID: id, TabID: "tab", DocumentID: "doc", Generation: 7, Status: "pending", RequiresApproval: true},
			ctx:    ctx, cancel: cancel,
		})
	}
	h, events := newCleanupHost(t, downloads, uploads)
	ds := cleanupCommand[Download](t, h, "download-list", "")
	us := cleanupCommand[Upload](t, h, "upload-list", "")
	if len(ds) != len(creators) || len(us) != len(creators) {
		t.Fatal("list lost an approval request")
	}
	for i, creator := range creators {
		if ds[i].TaskID != creator || us[i].TaskID != creator || !ds[i].RequiresApproval || !us[i].RequiresApproval {
			t.Fatalf("creator or approval mutated on refresh: %+v %+v", ds[i], us[i])
		}
	}
	ds = cleanupCommand[Download](t, h, "download-cancel-pending", creators[1])
	us = cleanupCommand[Upload](t, h, "upload-cancel-pending", creators[1])
	if len(ds) != 1 || len(us) != 1 || ds[0].TaskID != creators[1] || us[0].TaskID != creators[1] {
		t.Fatalf("scoped results lost their creator: %+v %+v", ds, us)
	}
	download, upload := nextCleanupEvent(t, events), nextCleanupEvent(t, events)
	if download.TaskID != creators[1] || download.Download == nil || *download.Download != ds[0] || ds[0].Status != "cancelled" {
		t.Fatalf("download event disagrees with snapshot: %+v", download)
	}
	if upload.TaskID != creators[1] || upload.Upload == nil || *upload.Upload != us[0] || us[0].Status != "cancelled" {
		t.Fatalf("upload event disagrees with snapshot: %+v", upload)
	}
}
