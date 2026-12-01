//! Group bot commands received through the authenticated Feishu bridge.
use crate::{
    cli::Ctx,
    domain::ports::VulnService,
    input::http::{handlers::receipts, response::ApiError},
    output::{db::sqlite::Db, push::feishu_app::FeishuApp},
};
use poem::{
    handler,
    http::StatusCode,
    web::{Data, Json},
};
use sea_orm::{ConnectionTrait, DatabaseBackend, Statement};
use serde::Deserialize;
use serde_json::{Value, json};

fn q(sql: &str, values: Vec<sea_orm::Value>) -> Statement {
    Statement::from_sql_and_values(DatabaseBackend::Sqlite, sql, values)
}
fn db_error(e: sea_orm::DbErr) -> ApiError {
    log::error!("bot command database error: {e}");
    ApiError::InternalServerError("数据库操作失败".into())
}

#[derive(Deserialize)]
pub struct Admin {
    app_id: String,
    open_id: String,
}

#[handler]
pub async fn list_admins<S: VulnService + Send + Sync + 'static>(
    state: Data<&Ctx<S>>,
) -> Result<Json<Value>, ApiError> {
    let rows = state
        .db
        .orm()
        .query_all(q(
            "SELECT app_id,open_id FROM feishu_command_admin ORDER BY app_id,open_id",
            vec![],
        ))
        .await
        .map_err(db_error)?;
    let mut admins = Vec::new();
    for row in rows {
        admins.push(json!({"app_id":row.try_get::<String>("", "app_id").map_err(db_error)?,"open_id":row.try_get::<String>("", "open_id").map_err(db_error)?}));
    }
    Ok(Json(json!({"data":admins})))
}

#[handler]
pub async fn add_admin<S: VulnService + Send + Sync + 'static>(
    state: Data<&Ctx<S>>,
    Json(body): Json<Admin>,
) -> Result<StatusCode, ApiError> {
    let app = body.app_id.trim();
    let user = body.open_id.trim();
    if !app.starts_with("cli_")
        || app.len() > 100
        || !user.starts_with("ou_")
        || user.len() > 100
        || !user.chars().all(|c| c.is_ascii_alphanumeric() || c == '_')
    {
        return Err(ApiError::BadRequest("应用或 Open ID 无效".into()));
    }
    let result = state.db.orm().execute(q("INSERT INTO feishu_command_admin(app_id,open_id) SELECT app_id,? FROM feishu_app WHERE app_id=? ON CONFLICT DO NOTHING",vec![user.into(),app.into()])).await.map_err(db_error)?;
    if result.rows_affected() == 0 {
        return Err(ApiError::BadRequest("应用不存在或管理员已添加".into()));
    }
    Ok(StatusCode::NO_CONTENT)
}

#[handler]
pub async fn delete_admin<S: VulnService + Send + Sync + 'static>(
    state: Data<&Ctx<S>>,
    Json(body): Json<Admin>,
) -> Result<StatusCode, ApiError> {
    state
        .db
        .orm()
        .execute(q(
            "DELETE FROM feishu_command_admin WHERE app_id=? AND open_id=?",
            vec![body.app_id.into(), body.open_id.into()],
        ))
        .await
        .map_err(db_error)?;
    Ok(StatusCode::NO_CONTENT)
}

fn field<'a>(value: &'a Value, pointer: &str) -> &'a str {
    value.pointer(pointer).and_then(Value::as_str).unwrap_or("")
}

pub async fn receive(db: Db, event: Value) -> Result<StatusCode, StatusCode> {
    if field(&event, "/header/event_type") != "im.message.receive_v1"
        || field(&event, "/event/message/chat_type") != "group"
        || field(&event, "/event/message/message_type") != "text"
        || field(&event, "/event/sender/sender_type") != "user"
    {
        return Ok(StatusCode::OK);
    }
    let app = field(&event, "/header/app_id");
    let tenant = field(&event, "/header/tenant_key");
    let event_id = field(&event, "/header/event_id");
    let message = field(&event, "/event/message/message_id");
    let chat = field(&event, "/event/message/chat_id");
    let user = field(&event, "/event/sender/sender_id/open_id");
    if [app, tenant, event_id, message, chat, user]
        .iter()
        .any(|s| s.is_empty() || s.len() > 200)
    {
        return Ok(StatusCode::OK);
    }
    let mentions = event
        .pointer("/event/message/mentions")
        .and_then(Value::as_array);
    let Some(mentions) = mentions else {
        return Ok(StatusCode::OK);
    };
    if mentions.is_empty() {
        return Ok(StatusCode::OK);
    }
    let content: Value = match serde_json::from_str(field(&event, "/event/message/content")) {
        Ok(v) => v,
        Err(_) => return Ok(StatusCode::OK),
    };
    let command = field(&content, "/text").to_owned();
    let bot_mentions: Vec<(String, String)> = mentions
        .iter()
        .filter_map(|m| {
            let id = m.pointer("/id/open_id")?.as_str()?;
            let key = m.get("key")?.as_str()?;
            Some((id.to_owned(), key.to_owned()))
        })
        .collect();
    if command.len() > 512 || bot_mentions.is_empty() {
        return Ok(StatusCode::OK);
    }
    let orm = db.orm();
    let app_row=orm.query_one(q("SELECT a.app_secret FROM feishu_app a JOIN feishu_chat c ON c.app_id=a.id WHERE a.app_id=? AND a.enabled=1 AND (a.tenant_key=? OR a.tenant_key='') AND c.chat_id=? AND c.enabled=1",vec![app.into(),tenant.into(),chat.into()])).await.map_err(|_|StatusCode::INTERNAL_SERVER_ERROR)?;
    let Some(app_row) = app_row else {
        return Ok(StatusCode::OK);
    };
    let secret: String = app_row
        .try_get("", "app_secret")
        .map_err(|_| StatusCode::INTERNAL_SERVER_ERROR)?;
    let inserted=orm.execute(q("INSERT INTO feishu_command_event(app_id,event_id,message_id) VALUES(?,?,?) ON CONFLICT DO NOTHING",vec![app.into(),event_id.into(),message.into()])).await.map_err(|_|StatusCode::INTERNAL_SERVER_ERROR)?;
    if inserted.rows_affected() == 0 {
        return Ok(StatusCode::OK);
    }
    let (app, chat, user, message) = (
        app.to_owned(),
        chat.to_owned(),
        user.to_owned(),
        message.to_owned(),
    );
    tokio::spawn(async move {
        let client = match FeishuApp::new(app.clone(), secret) {
            Ok(client) => client,
            Err(e) => {
                log::warn!("bot client failed: {e}");
                return;
            }
        };
        let bot_id = match client.bot_open_id().await {
            Ok(id) => id,
            Err(e) => {
                log::warn!("bot identity lookup failed: {e}");
                return;
            }
        };
        let Some((_, key)) = bot_mentions.iter().find(|(id, _)| *id == bot_id) else {
            return;
        };
        let command = command.replace(key, " ");
        let response = execute(&db, &app, &chat, &user, &command)
            .await
            .unwrap_or_else(|e| {
                log::error!("bot command failed: {e}");
                "处理失败，请联系管理员检查日志。".into()
            });
        if let Err(e) = client.reply_text(&message, &response).await {
            log::warn!("bot reply failed: {e}");
        }
    });
    Ok(StatusCode::OK)
}

const HELP: &str = "VulnFeed 命令：\n帮助\n查询 CVE编号\n回执 确认单编号\n发起确认 CVE编号（管理员）\n催办 确认单编号（管理员）";

async fn execute(
    db: &Db,
    app: &str,
    chat: &str,
    user: &str,
    command: &str,
) -> Result<String, String> {
    let parts: Vec<_> = command.split_whitespace().collect();
    if parts.is_empty() || parts[0] == "帮助" || parts[0].eq_ignore_ascii_case("help") {
        return Ok(HELP.into());
    }
    let orm = db.orm();
    let write = matches!(parts[0], "发起确认" | "催办");
    if write {
        let allowed = orm
            .query_one(q(
                "SELECT 1 AS ok FROM feishu_command_admin WHERE app_id=? AND open_id=?",
                vec![app.into(), user.into()],
            ))
            .await
            .map_err(|e| e.to_string())?
            .is_some();
        if !allowed {
            return Ok("该命令仅限已配置的机器人管理员使用。".into());
        }
    }
    if parts.len() != 2 {
        return Ok(HELP.into());
    }
    match parts[0] {
        "查询" | "发起确认" => {
            let key = parts[1].trim();
            let row=orm.query_one(q("SELECT id,key,title,cve,severity,disclosure FROM vuln_information WHERE key=? COLLATE NOCASE OR (cve<>'' AND cve=? COLLATE NOCASE) ORDER BY id DESC LIMIT 1",vec![key.into(),key.into()])).await.map_err(|e| e.to_string())?;
            let Some(row) = row else {
                return Ok("未找到该漏洞，请检查漏洞编号。".into());
            };
            let id: i64 = row.try_get("", "id").map_err(|e| e.to_string())?;
            if write {
                let case_id = crate::output::receipts::create_case(&orm, "vuln", id)
                    .await
                    .map_err(|e| e.to_string())?;
                let task = orm
                    .query_one(q(
                        "SELECT id FROM receipt_task WHERE case_id=? LIMIT 1",
                        vec![case_id.into()],
                    ))
                    .await
                    .map_err(|e| e.to_string())?
                    .ok_or("确认任务不存在")?;
                let task_id: i64 = task.try_get("", "id").map_err(|e| e.to_string())?;
                return Ok(match receipts::deliver_task(db, task_id).await {
                    Ok(_) => format!("确认单 #{case_id} 已处理，请查看接收群。"),
                    Err(e) => format!("确认单 #{case_id} 发送失败：{e}"),
                });
            }
            let title: String = row.try_get("", "title").map_err(|e| e.to_string())?;
            let severity: String = row.try_get("", "severity").map_err(|e| e.to_string())?;
            let id_text: String = row.try_get("", "key").map_err(|e| e.to_string())?;
            let cve: String = row.try_get("", "cve").map_err(|e| e.to_string())?;
            let case=orm.query_one(q("SELECT id,status FROM receipt_case WHERE source_type='vuln' AND source_id=? ORDER BY id DESC LIMIT 1",vec![id.into()])).await.map_err(|e|e.to_string())?;
            let case_info = match case {
                Some(c) => format!(
                    "确认单 #{}（{}）",
                    c.try_get::<i64>("", "id").map_err(|e| e.to_string())?,
                    if c.try_get::<String>("", "status")
                        .map_err(|e| e.to_string())?
                        == "open"
                    {
                        "进行中"
                    } else {
                        "已关闭"
                    }
                ),
                None => "尚未发起确认".into(),
            };
            Ok(format!(
                "{title}\n编号：{id_text} {cve}\n危害等级：{severity}\n{case_info}"
            ))
        }
        "回执" | "催办" => {
            let Ok(case_id) = parts[1].trim_start_matches('#').parse::<i64>() else {
                return Ok("请提供数字确认单编号，例如：回执 123".into());
            };
            let row=orm.query_one(q("SELECT c.title,c.status,t.id FROM receipt_case c JOIN receipt_task t ON t.case_id=c.id WHERE c.id=? AND EXISTS(SELECT 1 FROM receipt_delivery d WHERE d.case_id=c.id AND d.app_id=? AND d.chat_id=? AND d.message_id IS NOT NULL AND d.withdrawn=0) LIMIT 1",vec![case_id.into(),app.into(),chat.into()])).await.map_err(|e|e.to_string())?;
            let Some(row) = row else {
                return Ok("确认单不存在，或未发送到本群。".into());
            };
            let task_id: i64 = row.try_get("", "id").map_err(|e| e.to_string())?;
            if write {
                return Ok(
                    match crate::output::receipt_remind::send_reminder(&orm, task_id).await {
                        Ok(outcome) => format!(
                            "催办完成：成功 {}，失败 {}。",
                            outcome.sent.len(),
                            outcome.failed.len()
                        ),
                        Err(e) => format!("催办失败：{e}"),
                    },
                );
            }
            let pending = crate::output::receipts::pending_dimensions(&orm, task_id)
                .await
                .map_err(|e| e.to_string())?;
            let title: String = row.try_get("", "title").map_err(|e| e.to_string())?;
            let status: String = row.try_get("", "status").map_err(|e| e.to_string())?;
            let names = if pending.is_empty() {
                "无".to_owned()
            } else {
                pending
                    .iter()
                    .map(|(_, name, _)| name.as_str())
                    .collect::<Vec<_>>()
                    .join("、")
            };
            Ok(format!(
                "确认单 #{case_id}：{title}\n状态：{}\n未完成维度：{names}",
                if status == "open" {
                    "进行中"
                } else {
                    "已关闭"
                }
            ))
        }
        _ => Ok(HELP.into()),
    }
}

#[cfg(test)]
mod tests {
    use super::*;
    #[tokio::test]
    async fn commands_require_admin_and_group_delivery() {
        let pool = sqlx::sqlite::SqlitePoolOptions::new()
            .max_connections(1)
            .connect("sqlite::memory:")
            .await
            .unwrap();
        sqlx::migrate!("./migrations").run(&pool).await.unwrap();
        sqlx::query("INSERT INTO vuln_information(key,title,cve,severity) VALUES('AVD-1','测试漏洞','CVE-2026-12345','high')").execute(&pool).await.unwrap();
        let db = Db::test_pool(pool);
        let found = execute(&db, "cli_a", "oc_a", "ou_user", "查询 CVE-2026-12345")
            .await
            .unwrap();
        assert!(found.contains("测试漏洞"));
        assert!(
            execute(&db, "cli_a", "oc_a", "ou_user", "发起确认 CVE-2026-12345")
                .await
                .unwrap()
                .contains("管理员")
        );
        assert!(
            execute(&db, "cli_a", "oc_a", "ou_user", "回执 1")
                .await
                .unwrap()
                .contains("未发送到本群")
        );
        assert!(
            execute(&db, "cli_a", "oc_a", "ou_user", "帮助")
                .await
                .unwrap()
                .contains("查询")
        );
    }
}
