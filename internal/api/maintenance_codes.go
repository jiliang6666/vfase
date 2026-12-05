package api

import "net/http"

const (
	CodePlanNotFound     = 1400
	CodePlanState        = 1401
	CodePlanStepFailed   = 1403
	CodePlanPath         = 1404
	CodePlanProtected    = 1405
	CodePlanCollision    = 1406
	CodePlanNoSpace      = 1407
	CodePlanDeleteDenied = 1408
	CodePlanSourceGone   = 1409
	CodePlanChanged      = 1410
	CodePlanCrossVolume  = 1411
	CodePlanSkipped      = 1412
	CodePlanPartial      = 1413
	CodePlanBusy         = 1414
	CodePlanCompleted    = 1415
)

func init() {
	for code, entry := range map[int]struct {
		status  int
		message string
	}{
		CodePlanNotFound:     {http.StatusNotFound, "计划不存在"},
		CodePlanState:        {http.StatusConflict, "计划状态不允许执行"},
		CodePlanStepFailed:   {http.StatusInternalServerError, "步骤执行失败"},
		CodePlanPath:         {http.StatusBadRequest, "目标路径超出媒体库范围"},
		CodePlanProtected:    {http.StatusForbidden, "目标命中保护区"},
		CodePlanCollision:    {http.StatusConflict, "目标已存在同名条目"},
		CodePlanNoSpace:      {http.StatusInsufficientStorage, "目标磁盘空间不足"},
		CodePlanDeleteDenied: {http.StatusForbidden, "删除被拒绝"},
		CodePlanSourceGone:   {http.StatusNotFound, "源文件不存在"},
		CodePlanChanged:      {http.StatusConflict, "源文件已被修改"},
		CodePlanCrossVolume:  {http.StatusForbidden, "跨卷移动不被允许"},
		CodePlanSkipped:      {http.StatusConflict, "步骤被跳过"},
		CodePlanPartial:      {http.StatusMultiStatus, "计划部分执行"},
		CodePlanBusy:         {http.StatusConflict, "文件被占用，无法操作"},
		CodePlanCompleted:    {http.StatusOK, "计划已全部完成"},
	} {
		codeStatus[code] = entry.status
		codeMessages[code] = entry.message
	}
}
