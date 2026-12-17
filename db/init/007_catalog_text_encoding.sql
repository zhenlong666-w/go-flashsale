USE flashsale;
SET NAMES utf8mb4;

-- Some existing demo volumes imported the UTF-8 fixture as MySQL latin1.
-- Only replace exact mojibake values; leave custom text and all business data alone.
UPDATE products AS p
JOIN (
    SELECT 'FLASH-KEYBOARD' AS sku_id, '机械键盘 K75' AS name,
           '75% 紧凑布局，适合日常办公和游戏。' AS description, '键盘' AS category
    UNION ALL SELECT 'FLASH-MOUSE', '无线鼠标 M2', '轻量外壳，双模连接，桌面更清爽。', '鼠标'
    UNION ALL SELECT 'FLASH-HEADSET', '无线耳机 H1', '包耳式设计，专注工作或游戏都舒适。', '耳机'
) AS fixture ON p.sku_id = fixture.sku_id
SET p.name = IF(
        HEX(p.name) = HEX(CONVERT(CONVERT(CAST(fixture.name AS BINARY) USING latin1) USING utf8mb4)),
        fixture.name, p.name),
    p.description = IF(
        HEX(p.description) = HEX(CONVERT(CONVERT(CAST(fixture.description AS BINARY) USING latin1) USING utf8mb4)),
        fixture.description, p.description),
    p.category = IF(
        HEX(p.category) = HEX(CONVERT(CONVERT(CAST(fixture.category AS BINARY) USING latin1) USING utf8mb4)),
        fixture.category, p.category);
