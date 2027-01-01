package ai

import (
	"crypto/sha256"
	"encoding/hex"
	"io"
	"os"
	"regexp"
	"strings"
)

// ParserVersionFor 返回指定解析引擎的解析器版本。解析流程或输出结构发生不兼容变化时递增。
func ParserVersionFor(engine string) string {
	switch engine {
	case "onnx":
		return "mediasorter-onnx-parser-v1"
	case "regex":
		return "mediasorter-regex-parser-v1"
	}
	return "mediasorter-parser-v1"
}

// ModelFingerprint 返回解析引擎对应的模型/规则指纹：
//   - onnx：实际加载的模型文件 + 实际加载的 tokenizer + labels（或默认标签集）的 SHA256 组合，仅在加载时计算一次；
//   - regex：规则解析器全部正则模式与版本标识的 SHA256，仅计算一次。
func ModelFingerprint(engine string) string {
	switch engine {
	case "onnx":
		if modelFingerprint != "" {
			return modelFingerprint
		}
		return "onnx-unavailable"
	case "regex":
		regexFingerprintOnce.Do(func() {
			h := sha256.New()
			patterns := []*regexp.Regexp{
				reYear, reSeason, reEpisode, reSE, reSeasonCN, reSeasonOrd, reSeasonWord,
				reEpisodeDash, reEpisodeCN, reEpisodeEP, reResPair, reX, reRes,
				reVideoCod, reAudioCod, reSource, reGroup, reContainer, reFourDigits, reDigits,
			}
			for _, re := range patterns {
				io.WriteString(h, re.String())
				h.Write([]byte{0})
			}
			// 非正则逻辑（内联正则、中文数字、噪声词、标题切分规则）纳入版本标识统一管理。
			io.WriteString(h, "regex-flow-v1|inline-digits-3-4|chinese-num|noise-list|title-extract")
			regexFingerprint = hex.EncodeToString(h.Sum(nil))
		})
		return regexFingerprint
	}
	return "unknown-engine"
}

// computeModelFingerprint 根据实际启用的模型文件、实际加载的词表文件与标签计算指纹。
// 未启用/未加载的模型文件不参与计算；labels 来自文件或内置默认标签集。
func computeModelFingerprint(modelPath, vocabPath, labelsPath string, labels []string) (string, error) {
	modelHash, err := fileSHA256(modelPath)
	if err != nil {
		return "", err
	}
	vocabHash, err := fileSHA256(vocabPath)
	if err != nil {
		return "", err
	}
	var labelsHash string
	if labelsPath != "" {
		labelsHash, err = fileSHA256(labelsPath)
		if err != nil {
			return "", err
		}
	} else {
		sum := sha256.Sum256([]byte("default-labels\n" + strings.Join(labels, "\n")))
		labelsHash = hex.EncodeToString(sum[:])
	}
	h := sha256.New()
	io.WriteString(h, "model="+modelHash+"\ntokenizer="+vocabHash+"\nlabels="+labelsHash+"\n")
	return hex.EncodeToString(h.Sum(nil)), nil
}

func fileSHA256(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}
