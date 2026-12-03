-- 各设备最近诊断
WITH ranked AS (
    SELECT *, ROW_NUMBER() OVER (PARTITION BY device ORDER BY ts DESC, rowid DESC) AS seq
    FROM diagnoses WHERE :device IS NULL OR device=:device
)
SELECT device AS 设备, fault AS 诊断, hz AS 主频Hz, peak AS 峰值幅度, ts AS 诊断时间, event AS 事件
FROM ranked WHERE seq=1 ORDER BY device;
