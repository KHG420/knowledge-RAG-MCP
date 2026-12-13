# 文档审核

管理端使用原服务身份和 AI Max 超级管理员授权。GET 和 PUT `/api/documents/{slug}/review?kb=claim-replies` 操作单个文档，审核只对当前索引校验和生效。读取返回当前审核信息，修改提交以下字段。

```json
{"version":"当前索引校验和","revision":0,"kind":"case","scope":"library","status":"pending","expiresAt":null}
```

类型可选 topic、case、template、reference。范围 library 表示允许本库检索，internal 仅供管理端检查。状态可选 pending、approved、rejected、retired。截止时间使用有时区的 RFC3339，达到时刻即失效，空值表示长期有效。服务生成 updatedAt、递增 revision。版本或修订不符返回 409。素材缺失或已删除返回 404。审核文件不完整时禁止复用。

抗辩库新文档默认待审。其他库未设置审核时保留原有可见性，显示 unmanaged。替换正文导致索引校验和变化后，已纳管文档需要重新审核。已有审核存放在现有数据卷的 .reviews 目录，按库名和文档标识组合哈希分开，使用临时文件和原子替换，单实例写入。一次审核只改一条记录。MCP 检索在返回内容前复核当前版本与有效期。管理端预览和检索验证仍可查看待审内容。

首批抗辩素材按已确认的版本清单初始化。部署回切保留审核目录。回切到不支持审核的旧版之前须阻止未审材料进入业务检索。
