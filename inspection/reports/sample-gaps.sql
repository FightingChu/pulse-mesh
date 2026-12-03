-- 最长相邻采样间隔
WITH adjacent AS (
    SELECT device, metric, event, ts, LAG(ts) OVER (PARTITION BY device, metric ORDER BY ts, rowid) AS prev
    FROM samples WHERE :device IS NULL OR device=:device
)
SELECT device AS 设备, metric AS 指标, prev AS 前次采样, ts AS 下次采样,
       ROUND((JULIANDAY(ts)-JULIANDAY(prev))*86400,3) AS 间隔秒, event AS 后次事件
FROM adjacent WHERE prev IS NOT NULL ORDER BY 间隔秒 DESC, ts DESC, device, metric, event;
