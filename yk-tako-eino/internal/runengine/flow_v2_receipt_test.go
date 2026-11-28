package runengine

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func flowV2TestReceipt(t *testing.T, signer *FlowHMACReceiptSigner, round int) (FlowModelUsageReceipt, string) {
	t.Helper()
	r, err := NewFlowModelUsageReceipt("tenant", "call", "model", round, 11, 7, true, "request", time.Date(2026, 11, 10, 1, 2, 3, 4, time.UTC))
	if err != nil {
		t.Fatal(err)
	}
	sig, err := signer.Sign(r)
	if err != nil {
		t.Fatal(err)
	}
	return r, sig
}

func TestFlowReceiptSignatureAndSpoolReplay(t *testing.T) {
	signer, err := NewFlowHMACReceiptSigner("mk_test")
	if err != nil {
		t.Fatal(err)
	}
	r, sig := flowV2TestReceipt(t, signer, 1)
	payload, err := FlowReceiptSignaturePayload(r)
	if err != nil {
		t.Fatal(err)
	}
	want := strings.Join([]string{r.ReceiptID, "tenant", "call", "1", "model", "11", "7", "true", "request", "2026-11-10T01:02:03.000000004Z"}, "\n")
	if string(payload) != want {
		t.Fatalf("signature payload = %q, want %q", payload, want)
	}
	if err := VerifyFlowReceiptSignature(signer.SecretHex, r, sig); err != nil {
		t.Fatal(err)
	}
	r.InputTokens++
	if err := VerifyFlowReceiptSignature(signer.SecretHex, r, sig); err == nil {
		t.Fatal("tampered receipt verified")
	}
	r.InputTokens--
	root := t.TempDir()
	if err := SpoolFlowReceipt(root, "call", 1, r, sig, signer.KeyID()); err != nil {
		t.Fatal(err)
	}
	if err := SpoolFlowReceipt(root, "call", 1, r, sig, signer.KeyID()); err != nil {
		t.Fatalf("idempotent spool: %v", err)
	}
	tampered := r
	tampered.InputTokens = 99
	if err := SpoolFlowReceipt(root, "call", 1, tampered, sig, signer.KeyID()); err == nil {
		t.Fatal("same spool name with different bytes accepted")
	}
	items, err := ReadFlowReceiptSpool(root)
	if err != nil || len(items) != 1 {
		t.Fatalf("read spool = %d, %v", len(items), err)
	}
	ingest := &flowV2ReceiptIngesterFake{duplicate: true}
	if err := ReplayFlowReceiptSpool(context.Background(), root, signer.KeyID(), signer.SecretHex, ingest); err != nil {
		t.Fatal(err)
	}
	if ingest.calls != 1 || ingest.keyID != signer.KeyID() || ingest.receipt.ReceiptID != r.ReceiptID {
		t.Fatalf("unexpected replay: %+v", ingest)
	}
	info, err := os.Stat(filepath.Join(root, flowV2ReceiptDir, items[0].Receipt.CallID+"-01-"+items[0].Receipt.ReceiptID+".json"))
	if err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("spool permissions: %v, %v", info, err)
	}
}

func TestFlowReceiptSpoolCorruptionIsExplicit(t *testing.T) {
	signer, _ := NewFlowHMACReceiptSigner("mk_test")
	r, sig := flowV2TestReceipt(t, signer, 2)
	root := t.TempDir()
	if err := SpoolFlowReceipt(root, "call", 2, r, sig, signer.KeyID()); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(root, flowV2ReceiptDir, "call-02-"+r.ReceiptID+".json")
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(strings.Replace(string(raw), `"roundNo":2`, `"roundNo":2,"roundNo":3`, 1)), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := ReadFlowReceiptSpool(root); err == nil {
		t.Fatal("duplicate-key spool accepted")
	}
	if err := os.WriteFile(path, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	var signed map[string]any
	if err := json.Unmarshal(raw, &signed); err != nil {
		t.Fatal(err)
	}
	signed["signature"] = "bad"
	raw, _ = json.Marshal(signed)
	if err := os.WriteFile(path, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := ReplayFlowReceiptSpool(context.Background(), root, signer.KeyID(), signer.SecretHex, &flowV2ReceiptIngesterFake{}); err == nil {
		t.Fatal("bad signature replayed")
	}
}

func TestFlowReceiptValidation(t *testing.T) {
	signer, _ := NewFlowHMACReceiptSigner("mk_test")
	r, _ := flowV2TestReceipt(t, signer, 50)
	for name, mutate := range map[string]func(*FlowModelUsageReceipt){
		"round":        func(r *FlowModelUsageReceipt) { r.RoundNo = 51 },
		"negative":     func(r *FlowModelUsageReceipt) { r.InputTokens = -1 },
		"newline":      func(r *FlowModelUsageReceipt) { r.ProviderRequestID = "x\ny" },
		"nonUTC":       func(r *FlowModelUsageReceipt) { r.FinishedAt = "2026-11-10T01:02:03+00:00" },
		"unsafeID":     func(r *FlowModelUsageReceipt) { r.CallID = "../call" },
		"nonCanonical": func(r *FlowModelUsageReceipt) { r.FinishedAt = "2026-11-10T01:02:03.000000000Z" },
	} {
		t.Run(name, func(t *testing.T) {
			copy := r
			mutate(&copy)
			if err := ValidateFlowModelUsageReceipt(copy); err == nil {
				t.Fatal("invalid receipt accepted")
			}
		})
	}
}

func TestFlowReceiptSpoolReplayForCallFiltersOthers(t *testing.T) {
	signer, err := NewFlowHMACReceiptSigner("mk_filter")
	if err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	at := time.Date(2026, 11, 10, 1, 2, 3, 4, time.UTC)
	keep, err := NewFlowModelUsageReceipt("tenant", "fc_keep", "model", 1, 11, 7, true, "request", at)
	if err != nil {
		t.Fatal(err)
	}
	keepSig, err := signer.Sign(keep)
	if err != nil {
		t.Fatal(err)
	}
	other, err := NewFlowModelUsageReceipt("tenant", "fc_other", "model", 1, 3, 2, true, "request", at)
	if err != nil {
		t.Fatal(err)
	}
	otherSig, err := signer.Sign(other)
	if err != nil {
		t.Fatal(err)
	}
	if err := SpoolFlowReceipt(root, keep.CallID, keep.RoundNo, keep, keepSig, signer.KeyID()); err != nil {
		t.Fatal(err)
	}
	if err := SpoolFlowReceipt(root, other.CallID, other.RoundNo, other, otherSig, signer.KeyID()); err != nil {
		t.Fatal(err)
	}
	ingest := &flowV2ReceiptIngesterFake{}
	if err := ReplayFlowReceiptSpoolForCall(context.Background(), root, "fc_keep", signer.KeyID(), signer.SecretHex, ingest); err != nil {
		t.Fatal(err)
	}
	if ingest.calls != 1 || ingest.receipt.CallID != "fc_keep" {
		t.Fatalf("for-call replay = %+v", ingest)
	}
}

func TestFlowReceiptSpoolReplayMatchesKeyIDAcrossKeys(t *testing.T) {
	oldSigner, err := NewFlowHMACReceiptSigner("mk_old")
	if err != nil {
		t.Fatal(err)
	}
	newSigner, err := NewFlowHMACReceiptSigner("mk_new")
	if err != nil {
		t.Fatal(err)
	}
	r, sig := flowV2TestReceipt(t, oldSigner, 3)
	root := t.TempDir()
	if err := SpoolFlowReceipt(root, "call", 3, r, sig, oldSigner.KeyID()); err != nil {
		t.Fatal(err)
	}
	ingest := &flowV2ReceiptIngesterFake{}
	keys := []FlowModelUsageKey{
		{KeyID: newSigner.KeyID(), SecretBytea: []byte(newSigner.SecretHex)},
		{KeyID: oldSigner.KeyID(), SecretBytea: []byte(oldSigner.SecretHex)},
	}
	if err := ReplayFlowReceiptSpoolKeys(context.Background(), root, keys, ingest); err != nil {
		t.Fatal(err)
	}
	if ingest.calls != 1 || ingest.keyID != oldSigner.KeyID() {
		t.Fatalf("replay used wrong key: %+v", ingest)
	}
	// Legacy spool without keyId must still verify by trying secrets.
	legacyRoot := t.TempDir()
	raw, err := json.Marshal(flowV2SignedReceipt{Receipt: r, Signature: sig})
	if err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(legacyRoot, flowV2ReceiptDir)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	name := fmt.Sprintf("%s-%02d-%s.json", r.CallID, r.RoundNo, r.ReceiptID)
	if err := os.WriteFile(filepath.Join(dir, name), raw, 0o600); err != nil {
		t.Fatal(err)
	}
	ingest = &flowV2ReceiptIngesterFake{}
	if err := ReplayFlowReceiptSpoolKeys(context.Background(), legacyRoot, keys, ingest); err != nil {
		t.Fatal(err)
	}
	if ingest.calls != 1 || ingest.keyID != oldSigner.KeyID() {
		t.Fatalf("legacy replay used wrong key: %+v", ingest)
	}
}

type flowV2ReceiptIngesterFake struct {
	calls     int
	keyID     string
	receipt   FlowModelUsageReceipt
	duplicate bool
	err       error
}

func (f *flowV2ReceiptIngesterFake) IngestModelReceipt(_ context.Context, keyID string, receipt FlowModelUsageReceipt, _ string, _ map[string]any) (string, error) {
	f.calls++
	f.keyID, f.receipt = keyID, receipt
	if f.duplicate {
		return "duplicate", nil
	}
	return "accepted", f.err
}

var _ FlowReceiptIngester = (*flowV2ReceiptIngesterFake)(nil)
