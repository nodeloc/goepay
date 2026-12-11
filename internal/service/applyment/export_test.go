package applyment

import "testing"

// SetUploadQuotaForTest 临时调整进件材料的上传配额（测试结束后恢复）。
func SetUploadQuotaForTest(t *testing.T, dayFiles int, dayBytes int64, totalFiles int, totalBytes int64) {
	t.Helper()
	a, b, c, d := uploadDayFiles, uploadDayBytes, uploadTotalFiles, uploadTotalBytes
	uploadDayFiles, uploadDayBytes, uploadTotalFiles, uploadTotalBytes = dayFiles, dayBytes, totalFiles, totalBytes
	t.Cleanup(func() { uploadDayFiles, uploadDayBytes, uploadTotalFiles, uploadTotalBytes = a, b, c, d })
}
