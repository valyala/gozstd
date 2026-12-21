package gozstd

/*
#cgo CFLAGS: -O3

#define ZSTD_STATIC_LINKING_ONLY
#include "zstd.h"
#include "zstd_errors.h"

#include <stdlib.h>  // for malloc/free
#include <stdint.h>  // for uintptr_t

// The following *_wrapper functions allow avoiding memory allocations
// durting calls from Go.
// See https://github.com/golang/go/issues/24450 .

static size_t ZSTD_initDStream_usingDDict_wrapper(uintptr_t ds, uintptr_t dict) {
    ZSTD_DStream *zds = (ZSTD_DStream *)ds;
    size_t rv = ZSTD_DCtx_reset(zds, ZSTD_reset_session_and_parameters);
    if (rv != 0) {
        return rv;
    }
    return ZSTD_DCtx_refDDict(zds, (ZSTD_DDict *)dict);
}

// Same as ZSTD_MAXWINDOWSIZE_DEFAULT from zstd_decompress.c,
// which limits window size for ZSTD_createDStream.
#define GOZSTD_MAX_WINDOW_SIZE ((1ULL << ZSTD_WINDOWLOG_LIMIT_DEFAULT) + 1)

static size_t ZSTD_estimateDStreamSize_fromFrame_wrapper(uintptr_t src, size_t srcSize) {
    ZSTD_FrameHeader zfh;
    size_t const rv = ZSTD_getFrameHeader(&zfh, (const void*)src, srcSize);
    if (ZSTD_isError(rv)) {
        return rv;
    }
    if (rv > 0) {
        return (size_t)-ZSTD_error_srcSize_wrong;
    }
    if (zfh.windowSize > GOZSTD_MAX_WINDOW_SIZE) {
        return (size_t)-ZSTD_error_frameParameter_windowTooLarge;
    }
    return ZSTD_estimateDStreamSize((size_t)zfh.windowSize);
}

static size_t ZSTD_decompressStream_wrapper(uintptr_t ds, uintptr_t output, uintptr_t input) {
    return ZSTD_decompressStream((ZSTD_DStream*)ds, (ZSTD_outBuffer*)output, (ZSTD_inBuffer*)input);
}
*/
import "C"

import (
	"fmt"
	"io"
	"runtime"
	"unsafe"
)

var (
	dstreamInBufSize  = C.ZSTD_DStreamInSize()
	dstreamOutBufSize = C.ZSTD_DStreamOutSize()
	streamInitSize    = int(C.ZSTD_estimateDStreamSize(1 << C.ZSTD_WINDOWLOG_MIN))
)

// Reader implements zstd reader.
type Reader struct {
	r  io.Reader
	ds *C.ZSTD_DStream
	dd *DDict

	inBuf  *C.ZSTD_inBuffer
	outBuf *C.ZSTD_outBuffer

	inBufGo  []byte
	outBufGo []byte

	staticStreamBuf []byte

	frameStart bool

	limit int
}

// NewReader returns new zstd reader reading compressed data from r.
//
// Call Release when the Reader is no longer needed.
func NewReader(r io.Reader) *Reader {
	return NewReaderDict(r, nil)
}

// NewReaderDict returns new zstd reader reading compressed data from r
// using the given DDict.
//
// Call Release when the Reader is no longer needed.
func NewReaderDict(r io.Reader, dd *DDict) *Reader {
	zr := &Reader{
		r:          r,
		dd:         dd,
		inBuf:      &C.ZSTD_inBuffer{},
		outBuf:     &C.ZSTD_outBuffer{},
		inBufGo:    make([]byte, dstreamInBufSize),
		outBufGo:   make([]byte, dstreamOutBufSize),
		frameStart: true,
	}

	zr.initStaticDStream(streamInitSize)
	zr.inBuf.src = unsafe.Pointer(&zr.inBufGo[0])
	zr.outBuf.dst = unsafe.Pointer(&zr.outBufGo[0])

	runtime.SetFinalizer(zr, freeDStream)
	return zr
}

// Reset resets zr to read from r using the given dictionary dd.
func (zr *Reader) Reset(r io.Reader, dd *DDict) {
	zr.inBuf.size = 0
	zr.inBuf.pos = 0
	zr.outBuf.size = 0
	zr.outBuf.pos = 0
	zr.frameStart = true
	zr.limit = 0

	zr.dd = dd
	initDStream(zr.ds, zr.dd)

	zr.r = r
}

func (zr *Reader) initStaticDStream(size int) {
	zr.staticStreamBuf = make([]byte, size)
	zr.ds = C.ZSTD_initStaticDStream(unsafe.Pointer(&zr.staticStreamBuf[0]), C.size_t(size))
	if zr.ds == nil {
		panic("cannot initStaticDStream")
	}
	initDStream(zr.ds, zr.dd)
}

func (zr *Reader) ensureDStreamSize() error {
	for {
		estimatedBufSize := C.ZSTD_estimateDStreamSize_fromFrame_wrapper(
			C.uintptr_t(uintptr(unsafe.Pointer(&zr.inBufGo[0]))+uintptr(zr.inBuf.pos)),
			zr.inBuf.size-zr.inBuf.pos)
		if C.ZSTD_getErrorCode(estimatedBufSize) != 0 {
			if C.ZSTD_getErrorCode(estimatedBufSize) == C.ZSTD_error_srcSize_wrong {
				// inBuf doesn't have complete frameHeader.
				if err := zr.fillInBuf(); err != nil {
					return err
				}
				continue
			}
			return fmt.Errorf("cannot estimate stream size: %s", errStr(estimatedBufSize))
		}
		if int(estimatedBufSize) <= len(zr.staticStreamBuf) {
			return nil
		}
		zr.initStaticDStream(int(estimatedBufSize))
		return nil
	}

}

func initDStream(ds *C.ZSTD_DStream, dd *DDict) {
	var ddict *C.ZSTD_DDict
	if dd != nil {
		ddict = dd.p
	}
	result := C.ZSTD_initDStream_usingDDict_wrapper(
		C.uintptr_t(uintptr(unsafe.Pointer(ds))),
		C.uintptr_t(uintptr(unsafe.Pointer(ddict))))
	ensureNoError("ZSTD_initDStream_usingDDict", result)
}

func freeDStream(v interface{}) {
	v.(*Reader).Release()
}

// Release releases all the resources occupied by zr.
//
// zr cannot be used after the release.
func (zr *Reader) Release() {
	if zr.ds == nil {
		return
	}

	zr.ds = nil

	zr.inBuf = nil
	zr.inBufGo = nil

	zr.outBuf = nil
	zr.outBufGo = nil

	zr.staticStreamBuf = nil

	zr.r = nil
	zr.dd = nil
}

// Close alias to Release to implement io.ReadCloser.
func (zr *Reader) Close() error {
	zr.Release()
	return nil
}

// WriteTo writes all the data from zr to w.
//
// It returns the number of bytes written to w.
func (zr *Reader) WriteTo(w io.Writer) (int64, error) {
	nn := int64(0)
	for {
		if zr.outBuf.pos == zr.outBuf.size {
			if err := zr.fillOutBuf(); err != nil {
				if err == io.EOF {
					return nn, nil
				}
				return nn, err
			}
		}
		n, err := w.Write(zr.outBufGo[zr.outBuf.pos:zr.outBuf.size])
		zr.outBuf.pos += C.size_t(n)
		nn += int64(n)
		if zr.limit > 0 && nn > int64(zr.limit) {
			return nn, fmt.Errorf("decompressed data size: %d exceeds limit: %d", nn, zr.limit)
		}
		if err != nil {
			return nn, err
		}
	}
}

// Read reads up to len(p) bytes from zr to p.
func (zr *Reader) Read(p []byte) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}

	if zr.outBuf.pos == zr.outBuf.size {
		if err := zr.fillOutBuf(); err != nil {
			return 0, err
		}
	}

	n := copy(p, zr.outBufGo[zr.outBuf.pos:zr.outBuf.size])
	zr.outBuf.pos += C.size_t(n)
	return n, nil
}

func (zr *Reader) fillOutBuf() error {
	if zr.inBuf.pos == zr.inBuf.size && zr.outBuf.size < dstreamOutBufSize {
		// inBuf is empty and the previously decompressed data size
		// is smaller than the maximum possible zr.outBuf.size.
		// This means that the internal buffer in zr.ds doesn't contain
		// more data to decompress, so read new data into inBuf.
		if err := zr.fillInBuf(); err != nil {
			return err
		}
	}

tryDecompressAgain:
	if zr.frameStart {
		if err := zr.ensureDStreamSize(); err != nil {
			return err
		}
	}
	// Try decompressing inBuf into outBuf.
	zr.outBuf.size = dstreamOutBufSize
	zr.outBuf.pos = 0
	prevInBufPos := zr.inBuf.pos
	result := C.ZSTD_decompressStream_wrapper(
		C.uintptr_t(uintptr(unsafe.Pointer(zr.ds))),
		C.uintptr_t(uintptr(unsafe.Pointer(zr.outBuf))),
		C.uintptr_t(uintptr(unsafe.Pointer(zr.inBuf))))
	zr.outBuf.size = zr.outBuf.pos
	zr.outBuf.pos = 0

	if C.ZSTD_getErrorCode(result) != 0 {
		return fmt.Errorf("cannot decompress data: %s", errStr(result))
	}
	zr.frameStart = result == 0
	if zr.outBuf.size > 0 {
		// Something has been decompressed to outBuf. Return it.
		return nil
	}

	// Nothing has been decompressed from inBuf.
	if zr.inBuf.pos != prevInBufPos && zr.inBuf.pos < zr.inBuf.size {
		// Data has been consumed from inBuf, but decompressed
		// into nothing. There is more data in inBuf, so try
		// decompressing it again.
		goto tryDecompressAgain
	}

	// Either nothing has been consumed from inBuf or it has been
	// decompressed into nothing and inBuf became empty.
	// Read more data into inBuf and try decompressing again.
	if err := zr.fillInBuf(); err != nil {
		return err
	}
	goto tryDecompressAgain
}

func (zr *Reader) fillInBuf() error {
	// Copy the remaining data to the start of inBuf.
	copy(zr.inBufGo[:dstreamInBufSize], zr.inBufGo[zr.inBuf.pos:zr.inBuf.size])
	zr.inBuf.size -= zr.inBuf.pos
	zr.inBuf.pos = 0

readAgain:
	// Read more data into inBuf.
	n, err := zr.r.Read(zr.inBufGo[zr.inBuf.size:dstreamInBufSize])
	zr.inBuf.size += C.size_t(n)
	if err == nil {
		if n == 0 {
			// Nothing has been read. Try reading data again.
			goto readAgain
		}
		return nil
	}
	if n > 0 {
		// Do not return error if at least a single byte read, i.e. forward progress is made.
		return nil
	}
	if err == io.EOF {
		// Do not wrap io.EOF, so the caller may notify the end of stream.
		return err
	}
	return fmt.Errorf("cannot read data from the underlying reader: %s", err)
}
