-- 缺少事件号的记录
WITH anonymous(device, source, metric, ts) AS (
    SELECT device, '样本', metric, ts FROM samples WHERE event=''
    UNION ALL SELECT device, '诊断', fault, ts FROM diagnoses WHERE event=''
    UNION ALL SELECT device, '告警', metric, ts FROM alerts WHERE event=''
)
SELECT device AS 设备, source AS 来源, metric AS 指标或故障, COUNT(*) AS 匿名记录数, MAX(ts) AS 最近发生
FROM anonymous WHERE :device IS NULL OR device=:device
GROUP BY device, source, metric ORDER BY 匿名记录数 DESC, device, source, metric;
