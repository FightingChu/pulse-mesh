-- 低频能量占比排行
SELECT device AS 设备, low AS 低频占比, hz AS 主频Hz, peak AS 峰值幅度, fault AS 诊断, ts AS 诊断时间, event AS 事件
FROM diagnoses WHERE :device IS NULL OR device=:device
ORDER BY low DESC, ts DESC, rowid DESC;
