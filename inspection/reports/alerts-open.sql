-- 待确认告警队列
SELECT device AS 设备, id AS 告警编号, level AS 等级, metric AS 指标, message AS 消息, ts AS 创建时间, event AS 事件
FROM alerts WHERE acked=0 AND (:device IS NULL OR device=:device)
ORDER BY CASE level WHEN 'critical' THEN 0 WHEN 'warning' THEN 1 ELSE 2 END, ts, rowid;
