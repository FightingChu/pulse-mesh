-- 高频能量占比排行
SELECT device AS 设备, high AS 高频占比, mid AS 中频占比, low AS 低频占比, fault AS 诊断, ts AS 诊断时间, event AS 事件
FROM diagnoses WHERE :device IS NULL OR device=:device
ORDER BY high DESC, ts DESC, rowid DESC;
