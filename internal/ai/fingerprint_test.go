package ai

import (
	"os"
	"path/filepath"
	"testing"
)

func writeTestFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestModelFingerprintTracksActiveAssets(t *testing.T) {
	// 保存并恢复 ai 包全局状态，避免影响其他测试
	oldVocab, oldLabels, oldNum := charVocab, aiLabels, aiNumLabels
	oldAssets, oldFP := assetsReady, modelFingerprint
	oldPAD, oldUNK, oldCLS, oldSEP := specialPAD, specialUNK, specialCLS, specialSEP
	t.Cleanup(func() {
		charVocab, aiLabels, aiNumLabels = oldVocab, oldLabels, oldNum
		assetsReady, modelFingerprint = oldAssets, oldFP
		specialPAD, specialUNK, specialCLS, specialSEP = oldPAD, oldUNK, oldCLS, oldSEP
	})

	dir := t.TempDir()
	int8Model := filepath.Join(dir, "model.int8.onnx")
	fp32Model := filepath.Join(dir, "model.onnx")
	tok := filepath.Join(dir, "tokenizer.json")
	lab := filepath.Join(dir, "labels.json")
	writeTestFile(t, int8Model, "int8-model-v1")
	writeTestFile(t, fp32Model, "fp32-model-v1")
	vocabV1 := `{"model":{"vocab":{"[PAD]":0,"[UNK]":1,"[CLS]":2,"[SEP]":3,"a":4}}}`
	writeTestFile(t, tok, vocabV1)
	writeTestFile(t, lab, `{"labels":["O","B-TITLE","I-TITLE"]}`)

	if err := LoadModelAssets(int8Model, ""); err != nil {
		t.Fatalf("LoadModelAssets: %v", err)
	}
	fp1 := ModelFingerprint("onnx")
	if len(fp1) != 64 {
		t.Fatalf("model fingerprint should be sha256 hex, got %q", fp1)
	}
	// 相同内容重复加载 → 指纹稳定
	if err := LoadModelAssets(int8Model, ""); err != nil {
		t.Fatal(err)
	}
	if ModelFingerprint("onnx") != fp1 {
		t.Fatal("fingerprint must be stable for identical assets")
	}

	// tokenizer 变化 → 指纹变化
	writeTestFile(t, tok, vocabV1+"\n")
	if err := LoadModelAssets(int8Model, ""); err != nil {
		t.Fatal(err)
	}
	fp2 := ModelFingerprint("onnx")
	if fp2 == fp1 {
		t.Fatal("tokenizer change must change fingerprint")
	}

	// labels 变化 → 指纹变化
	writeTestFile(t, lab, `{"labels":["O","B-TITLE","I-TITLE","B-YEAR","I-YEAR"]}`)
	if err := LoadModelAssets(int8Model, ""); err != nil {
		t.Fatal(err)
	}
	fp3 := ModelFingerprint("onnx")
	if fp3 == fp2 {
		t.Fatal("labels change must change fingerprint")
	}

	// 启用的 int8 模型文件内容变化 → 指纹变化（内容长度与旧值相同）
	writeTestFile(t, int8Model, "int8-model-v2")
	if err := LoadModelAssets(int8Model, ""); err != nil {
		t.Fatal(err)
	}
	fp4 := ModelFingerprint("onnx")
	if fp4 == fp3 {
		t.Fatal("active model file change must change fingerprint")
	}

	// 未启用的 fp32 模型变化不应影响 int8 的指纹
	writeTestFile(t, fp32Model, "fp32-model-v2")
	if err := LoadModelAssets(int8Model, ""); err != nil {
		t.Fatal(err)
	}
	fp5 := ModelFingerprint("onnx")
	if fp5 != fp4 {
		t.Fatal("inactive model.onnx must not affect fingerprint of enabled model.int8.onnx")
	}

	// 切换启用模型 → 指纹变化
	if err := LoadModelAssets(fp32Model, ""); err != nil {
		t.Fatal(err)
	}
	fp6 := ModelFingerprint("onnx")
	if fp6 == fp4 {
		t.Fatal("switching active model must change fingerprint")
	}

	// labels.json 缺失 → 使用内置默认标签集，指纹不同于文件标签
	if err := os.Remove(lab); err != nil {
		t.Fatal(err)
	}
	if err := LoadModelAssets(int8Model, ""); err != nil {
		t.Fatal(err)
	}
	fp7 := ModelFingerprint("onnx")
	if fp7 == fp4 || fp7 == fp6 || len(fp7) != 64 {
		t.Fatalf("default-labels fingerprint unexpected: %q", fp7)
	}

	// tokenizer 缺失 → 加载失败（AI 回退正则，不产生 onnx 指纹）
	if err := os.Remove(tok); err != nil {
		t.Fatal(err)
	}
	if err := LoadModelAssets(int8Model, ""); err == nil {
		t.Fatal("missing tokenizer must fail LoadModelAssets")
	}
}

func TestRegexFingerprintAndEngineVersion(t *testing.T) {
	if ParserVersionFor("onnx") == ParserVersionFor("regex") {
		t.Fatal("parser version must distinguish engines")
	}
	fp1 := ModelFingerprint("regex")
	fp2 := ModelFingerprint("regex")
	if fp1 == "" || len(fp1) != 64 || fp1 != fp2 {
		t.Fatalf("regex fingerprint unexpected: %q vs %q", fp1, fp2)
	}
	if ModelFingerprint("regex") == ModelFingerprint("onnx") {
		t.Fatal("regex and onnx fingerprints must differ")
	}
	// 未加载模型时引擎一定是 regex，且解析结果带实际引擎标识
	if ActiveEngine() != "regex" {
		t.Fatalf("without loaded ORT session ActiveEngine should be regex, got %q", ActiveEngine())
	}
	info := ParseWithEngine("onnx", "Some.Movie.2024.1080p.mkv")
	if info.Engine != "regex" || info.Title == "" {
		t.Fatalf("onnx unavailable must fall back to regex with actual engine set: %+v", info)
	}
}
