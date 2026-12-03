-- 严重遥测事件明细
SELECT device AS 设备, metric AS 指标, value AS 读数, temp AS 温度, ts AS 采样时间, event AS 事件
FROM samples WHERE level='critical' AND (:device IS NULL OR device=:device)
ORDER BY ts DESC, rowid DESC;
