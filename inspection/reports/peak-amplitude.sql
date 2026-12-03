-- 诊断峰值幅度排行
SELECT device AS 设备, peak AS 峰值幅度, hz AS 对应主频Hz, fault AS 诊断, ts AS 诊断时间, event AS 事件
FROM diagnoses WHERE :device IS NULL OR device=:device
ORDER BY peak DESC, ts DESC, rowid DESC;
