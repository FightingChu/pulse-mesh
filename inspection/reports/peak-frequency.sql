-- 主频时间序列
SELECT device AS 设备, ts AS 诊断时间, hz AS 主频Hz, fault AS 诊断, event AS 事件
FROM diagnoses WHERE :device IS NULL OR device=:device
ORDER BY ts DESC, rowid DESC;
