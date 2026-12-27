// Package ai 提供影视文件名的 AI 识别能力。
//
// 推理后端使用 ONNX Runtime C API（CPU），通过 CGO 绑定。
// 当未加载任何模型文件时，自动降级到内置规则解析器，
// 保证服务在没有模型的情况下也能正常工作。
//
// 实现说明：cgo 无法直接调用 C 结构体中的函数指针字段，
// 因此所有 ONNX Runtime 调用都通过本文件顶部的 static 包装函数完成。
package ai

/*
#include "onnxruntime_c_api.h"
#include <stdlib.h>
#include <string.h>
#if defined(_WIN32)
#include <windows.h>
#endif

// Windows 下强制按绝对路径加载本应用自带的 onnxruntime.dll，
// 避免 PATH 上其他程序（如剪映等）携带的旧版本 DLL 被优先加载导致 ABI 不匹配。
// 非 Windows 平台为空操作（由链接器/加载器处理）。
static int ms_load_runtime(const char* path) {
#if defined(_WIN32)
  HMODULE h = LoadLibraryA(path);
  return h != NULL;
#else
  (void)path;
  return 1;
#endif
}

#define MSORT_API() (OrtGetApiBase()->GetApi(ORT_API_VERSION))

// ---------------------------------------------------------------------------
// 环境与内存
// ---------------------------------------------------------------------------

static OrtStatus* ms_create_cpu_memory_info(OrtMemoryInfo** out) {
  return MSORT_API()->CreateCpuMemoryInfo(OrtDeviceAllocator, OrtMemTypeDefault, out);
}

static void ms_release_memory_info(OrtMemoryInfo* m) {
  MSORT_API()->ReleaseMemoryInfo(m);
}

static OrtStatus* ms_create_env(OrtEnv** out) {
  return MSORT_API()->CreateEnv(ORT_LOGGING_LEVEL_WARNING, "mediasorter", out);
}

static void ms_release_env(OrtEnv* e) { MSORT_API()->ReleaseEnv(e); }

// ---------------------------------------------------------------------------
// Session / SessionOptions
// ---------------------------------------------------------------------------

static OrtStatus* ms_create_session_options(OrtSessionOptions** out) {
  return MSORT_API()->CreateSessionOptions(out);
}

static void ms_release_session_options(OrtSessionOptions* o) { MSORT_API()->ReleaseSessionOptions(o); }

static OrtStatus* ms_add_session_config_entry(OrtSessionOptions* o, const char* key, const char* value) {
  return MSORT_API()->AddSessionConfigEntry(o, key, value);
}

// Windows 上 ORTCHAR_T 为 wchar_t，需要转换 UTF-8 路径。
static OrtStatus* ms_create_session(const OrtEnv* env, const char* model_path_utf8,
                                    const OrtSessionOptions* opts, OrtSession** out) {
#if defined(_WIN32)
  int wlen = MultiByteToWideChar(CP_UTF8, 0, model_path_utf8, -1, NULL, 0);
  if (wlen <= 0) return NULL;
  wchar_t* wpath = (wchar_t*)malloc(sizeof(wchar_t) * (wlen + 1));
  if (wpath == NULL) return NULL;
  MultiByteToWideChar(CP_UTF8, 0, model_path_utf8, -1, wpath, wlen);
  OrtStatus* st = MSORT_API()->CreateSession(env, wpath, opts, out);
  free(wpath);
  return st;
#else
  return MSORT_API()->CreateSession(env, model_path_utf8, opts, out);
#endif
}

static void ms_release_session(OrtSession* s) { MSORT_API()->ReleaseSession(s); }

static OrtStatus* ms_session_get_input_count(const OrtSession* s, size_t* out) {
  return MSORT_API()->SessionGetInputCount(s, out);
}

static OrtStatus* ms_session_get_output_count(const OrtSession* s, size_t* out) {
  return MSORT_API()->SessionGetOutputCount(s, out);
}

// 名称由 default allocator 分配，调用方负责 ms_free_alloc_string 释放。
// 注意：GetAllocatorWithDefaultOptions 返回的默认分配器是全局单例，
// 官方文档明确 "Returned value should NOT be freed"，不得 ReleaseAllocator。
static OrtStatus* ms_session_get_input_name(const OrtSession* s, size_t idx, char** out) {
  OrtAllocator* alloc = NULL;
  OrtStatus* st = MSORT_API()->GetAllocatorWithDefaultOptions(&alloc);
  if (st != NULL) return st;
  return MSORT_API()->SessionGetInputName(s, idx, alloc, out);
}

static OrtStatus* ms_session_get_output_name(const OrtSession* s, size_t idx, char** out) {
  OrtAllocator* alloc = NULL;
  OrtStatus* st = MSORT_API()->GetAllocatorWithDefaultOptions(&alloc);
  if (st != NULL) return st;
  return MSORT_API()->SessionGetOutputName(s, idx, alloc, out);
}

static void ms_free_alloc_string(char* p) {
  // 字符串由 default allocator（全局单例）分配，只释放字符串本身；
  // 分配器实例绝不能 ReleaseAllocator（会导致 free(): invalid pointer）。
  if (p == NULL) return;
  OrtAllocator* alloc = NULL;
  if (MSORT_API()->GetAllocatorWithDefaultOptions(&alloc) == NULL) {
    alloc->Free(alloc, p);
  }
}

// ---------------------------------------------------------------------------
// Tensor / Value
// ---------------------------------------------------------------------------

static OrtStatus* ms_create_tensor_i64(const OrtMemoryInfo* mem, void* data,
                                       size_t nbytes, int64_t d0, int64_t d1,
                                       OrtValue** out) {
  int64_t shape[2] = {d0, d1};
  return MSORT_API()->CreateTensorWithDataAsOrtValue(
      mem, data, nbytes, shape, 2, ONNX_TENSOR_ELEMENT_DATA_TYPE_INT64, out);
}

static void ms_release_value(OrtValue* v) { MSORT_API()->ReleaseValue(v); }

static OrtStatus* ms_run(OrtSession* s,
                         const char* const* in_names, const OrtValue* const* in_vals, size_t n_in,
                         const char* const* out_names, OrtValue** out_vals, size_t n_out) {
  return MSORT_API()->Run(s, NULL, in_names, in_vals, n_in, out_names, n_out, out_vals);
}

static OrtStatus* ms_get_tensor_data(const OrtValue* v, void** out) {
  return MSORT_API()->GetTensorMutableData((OrtValue*)v, out);
}

static OrtStatus* ms_tensor_shape_info(const OrtValue* v, OrtTensorTypeAndShapeInfo** out) {
  return MSORT_API()->GetTensorTypeAndShape(v, out);
}

static void ms_release_shape_info(OrtTensorTypeAndShapeInfo* i) { MSORT_API()->ReleaseTensorTypeAndShapeInfo(i); }

static OrtStatus* ms_tensor_dims(const OrtTensorTypeAndShapeInfo* i, int64_t* dims, size_t count) {
  size_t n = 0;
  OrtStatus* st = MSORT_API()->GetDimensionsCount(i, &n);
  if (st != NULL) return st;
  if (count < n) return NULL; // 调用方缓冲区不足
  return MSORT_API()->GetDimensions(i, dims, n);
}

static OrtStatus* ms_dims_count(const OrtTensorTypeAndShapeInfo* i, size_t* out) {
  return MSORT_API()->GetDimensionsCount(i, out);
}

// ---------------------------------------------------------------------------
// Status
// ---------------------------------------------------------------------------

static OrtErrorCode ms_status_code(const OrtStatus* s) {
  return MSORT_API()->GetErrorCode(s);
}

static const char* ms_status_message(const OrtStatus* s) {
  return MSORT_API()->GetErrorMessage(s);
}

static void ms_release_status(OrtStatus* s) { MSORT_API()->ReleaseStatus(s); }
*/
import "C"

import (
	"errors"
	"fmt"
	"sync"
	"unsafe"
)

// ortSession 封装一个 ONNX Runtime CPU 会话。
type ortSession struct {
	env     *C.OrtEnv
	memInfo *C.OrtMemoryInfo
	sess    *C.OrtSession

	inNames  []string
	outNames []string

	mu sync.Mutex
}

var (
	globalORT    *ortSession
	globalORTErr error
	ortInitOnce  sync.Once
)

func checkStatus(st *C.OrtStatus, ctx string) error {
	if st == nil {
		return nil
	}
	code := C.ms_status_code(st)
	msg := C.GoString(C.ms_status_message(st))
	C.ms_release_status(st)
	return fmt.Errorf("%s: %s (ort code=%d)", ctx, msg, int(code))
}

// InitORT 初始化全局 ONNX Runtime 环境并加载模型。
// modelPath 为空时只初始化环境（AI 保持关闭状态）。
// runtimeDLL 为可选的 onnxruntime 动态库绝对路径（Windows），用于避开
// PATH 上其他程序携带的旧版本 DLL。
func InitORT(modelPath string, intraOpThreads int, runtimeDLL string) error {
	ortInitOnce.Do(func() {
		if runtimeDLL != "" {
			cDLL := C.CString(runtimeDLL)
			ok := C.ms_load_runtime(cDLL)
			C.free(unsafe.Pointer(cDLL))
			if ok == 0 {
				globalORTErr = fmt.Errorf("加载 onnxruntime 失败: %s", runtimeDLL)
				return
			}
		}
		s := &ortSession{}

		var memInfo *C.OrtMemoryInfo
		if err := checkStatus(C.ms_create_cpu_memory_info(&memInfo), "CreateCpuMemoryInfo"); err != nil {
			globalORTErr = err
			return
		}
		s.memInfo = memInfo

		var env *C.OrtEnv
		if err := checkStatus(C.ms_create_env(&env), "CreateEnv"); err != nil {
			globalORTErr = err
			return
		}
		s.env = env

		if modelPath != "" {
			if err := s.load(modelPath, intraOpThreads); err != nil {
				globalORTErr = fmt.Errorf("加载模型失败: %w", err)
				s.Close()
				return
			}
		}
		globalORT = s
	})
	return globalORTErr
}

func (s *ortSession) load(modelPath string, intraOpThreads int) error {
	cPath := C.CString(modelPath)
	defer C.free(unsafe.Pointer(cPath))

	var sopts *C.OrtSessionOptions
	if err := checkStatus(C.ms_create_session_options(&sopts), "CreateSessionOptions"); err != nil {
		return err
	}
	defer C.ms_release_session_options(sopts)

	if intraOpThreads > 0 {
		key := C.CString("intra_op_num_threads")
		val := C.CString(fmt.Sprintf("%d", intraOpThreads))
		err := checkStatus(C.ms_add_session_config_entry(sopts, key, val), "AddSessionConfigEntry")
		C.free(unsafe.Pointer(key))
		C.free(unsafe.Pointer(val))
		if err != nil {
			return err
		}
	}

	var sess *C.OrtSession
	if err := checkStatus(C.ms_create_session(s.env, cPath, sopts, &sess), "CreateSession"); err != nil {
		return err
	}
	s.sess = sess

	var nIn, nOut C.size_t
	if err := checkStatus(C.ms_session_get_input_count(sess, &nIn), "SessionGetInputCount"); err != nil {
		return err
	}
	if err := checkStatus(C.ms_session_get_output_count(sess, &nOut), "SessionGetOutputCount"); err != nil {
		return err
	}

	for i := C.size_t(0); i < nIn; i++ {
		var name *C.char
		if err := checkStatus(C.ms_session_get_input_name(sess, i, &name), "SessionGetInputName"); err != nil {
			return err
		}
		s.inNames = append(s.inNames, C.GoString(name))
		C.ms_free_alloc_string(name)
	}
	for i := C.size_t(0); i < nOut; i++ {
		var name *C.char
		if err := checkStatus(C.ms_session_get_output_name(sess, i, &name), "SessionGetOutputName"); err != nil {
			return err
		}
		s.outNames = append(s.outNames, C.GoString(name))
		C.ms_free_alloc_string(name)
	}
	return nil
}

// Close 释放所有资源。
func (s *ortSession) Close() {
	if s == nil {
		return
	}
	if s.sess != nil {
		C.ms_release_session(s.sess)
		s.sess = nil
	}
	if s.memInfo != nil {
		C.ms_release_memory_info(s.memInfo)
		s.memInfo = nil
	}
	if s.env != nil {
		C.ms_release_env(s.env)
		s.env = nil
	}
}

// Ready 报告 AI 模型推理是否可用（模型会话已加载且词表/标签就绪）。
func Ready() bool {
	return globalORT != nil && globalORT.sess != nil && assetsReady
}

// ModelInfo 返回当前加载模型的输入/输出节点名与错误信息（用于诊断）。
func ModelInfo() (in, out []string, err error) {
	if globalORT == nil {
		return nil, nil, globalORTErr
	}
	return globalORT.inNames, globalORT.outNames, nil
}

// RunFloat32 用已加载模型执行一次推理。
// inputIDs / attentionMask 长度必须等于 seqLen；返回扁平的 logits。
func RunFloat32(inputIDs, attentionMask []int64, seqLen int) ([]float32, error) {
	s := globalORT
	if s == nil || s.sess == nil {
		return nil, errors.New("AI 模型未加载")
	}
	s.mu.Lock()
	defer s.mu.Unlock()

	if len(s.inNames) < 2 || len(s.outNames) < 1 {
		return nil, fmt.Errorf("模型节点不符合预期: in=%v out=%v", s.inNames, s.outNames)
	}
	if len(inputIDs) != seqLen || len(attentionMask) != seqLen {
		return nil, fmt.Errorf("输入长度不匹配: ids=%d mask=%d seqLen=%d", len(inputIDs), len(attentionMask), seqLen)
	}

	nBytes := len(inputIDs) * 8

	var idsVal, maskVal *C.OrtValue
	if err := checkStatus(C.ms_create_tensor_i64(s.memInfo,
		unsafe.Pointer(unsafe.SliceData(inputIDs)), C.size_t(nBytes),
		C.int64_t(1), C.int64_t(seqLen), &idsVal), "CreateTensor(ids)"); err != nil {
		return nil, err
	}
	defer C.ms_release_value(idsVal)

	if err := checkStatus(C.ms_create_tensor_i64(s.memInfo,
		unsafe.Pointer(unsafe.SliceData(attentionMask)), C.size_t(nBytes),
		C.int64_t(1), C.int64_t(seqLen), &maskVal), "CreateTensor(mask)"); err != nil {
		return nil, err
	}
	defer C.ms_release_value(maskVal)

	cIn0 := C.CString(s.inNames[0])
	cIn1 := C.CString(s.inNames[1])
	cOut0 := C.CString(s.outNames[0])
	defer C.free(unsafe.Pointer(cIn0))
	defer C.free(unsafe.Pointer(cIn1))
	defer C.free(unsafe.Pointer(cOut0))

	inNames := []*C.char{cIn0, cIn1}
	inVals := []*C.OrtValue{idsVal, maskVal}
	outNames := []*C.char{cOut0}
	outVals := make([]*C.OrtValue, 1)

	if err := checkStatus(C.ms_run(s.sess,
		&inNames[0], &inVals[0], 2,
		&outNames[0], &outVals[0], 1), "Run"); err != nil {
		return nil, err
	}
	defer C.ms_release_value(outVals[0])

	var dataPtr unsafe.Pointer
	if err := checkStatus(C.ms_get_tensor_data(outVals[0], &dataPtr), "GetTensorMutableData"); err != nil {
		return nil, err
	}
	var info *C.OrtTensorTypeAndShapeInfo
	if err := checkStatus(C.ms_tensor_shape_info(outVals[0], &info), "GetTensorTypeAndShapeInfo"); err != nil {
		return nil, err
	}
	defer C.ms_release_shape_info(info)

	var dimsCount C.size_t
	if err := checkStatus(C.ms_dims_count(info, &dimsCount), "GetDimensionsCount"); err != nil {
		return nil, err
	}
	dims := make([]C.int64_t, dimsCount)
	if err := checkStatus(C.ms_tensor_dims(info, &dims[0], dimsCount), "GetDimensions"); err != nil {
		return nil, err
	}
	total := 1
	for _, d := range dims {
		total *= int(d)
	}
	result := make([]float32, total)
	copy(result, unsafe.Slice((*float32)(dataPtr), total))
	return result, nil
}