-- 各设备各指标最近读数
WITH ranked AS (
    SELECT *, ROW_NUMBER() OVER (PARTITION BY device, metric ORDER BY ts DESC, rowid DESC) AS seq
    FROM samples WHERE :device IS NULL OR device=:device
)
SELECT device AS 设备, metric AS 指标, value AS 最近读数, ts AS 采样时间, event AS 事件
FROM ranked WHERE seq=1 ORDER BY device, metric;
