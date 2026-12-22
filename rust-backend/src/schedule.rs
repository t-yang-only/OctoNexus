//! Channel schedule window evaluation mirroring `internal/model/channel_schedule.go`.

use chrono::{DateTime, Datelike, Duration, FixedOffset, Local, TimeZone, Timelike};
use chrono_tz::Tz;
use std::str::FromStr;

#[derive(Debug, Clone)]
pub struct ScheduleSpec {
    pub start: u32, // minutes 0..1439
    pub end: u32,
    pub full_day: bool,
    pub days: [bool; 7],
    pub all_days: bool,
    pub tz: Option<Tz>,
}

fn parse_clock(value: &str) -> Option<u32> {
    let s = value.trim();
    let (h, m) = s.split_once(':')?;
    if h.is_empty() || h.len() > 2 || m.len() != 2 {
        return None;
    }
    if !h.chars().chain(m.chars()).all(|c| c.is_ascii_digit()) {
        return None;
    }
    let hour: u32 = h.parse().ok()?;
    let minute: u32 = m.parse().ok()?;
    if hour > 23 || minute > 59 {
        return None;
    }
    Some(hour * 60 + minute)
}

fn format_clock(minutes: u32) -> String {
    format!("{:02}:{:02}", minutes / 60, minutes % 60)
}

fn normalize_days(days: &[i32]) -> Result<Vec<i32>, String> {
    let mut seen = std::collections::HashSet::new();
    let mut out = Vec::with_capacity(days.len());
    for &day in days {
        if !(0..=6).contains(&day) {
            return Err(format!("schedule day {day} is out of range 0-6"));
        }
        if !seen.insert(day) {
            return Err(format!("schedule day {day} is duplicated"));
        }
        out.push(day);
    }
    out.sort_unstable();
    Ok(out)
}

fn parse_timezone(tz: &str) -> Result<Option<Tz>, String> {
    let t = tz.trim();
    if t.is_empty() {
        return Ok(None);
    }
    Tz::from_str(t)
        .map(Some)
        .map_err(|e| format!("invalid schedule timezone \"{t}\": {e}"))
}

/// Normalize schedule fields (trim, HH:MM format, sorted days) and validate.
/// Mirrors `ChannelConfig.NormalizeSchedule`.
pub fn normalize_schedule(
    schedule_enabled: bool,
    start: &str,
    end: &str,
    days: &[i32],
    timezone: &str,
) -> Result<(String, String, Vec<i32>, String), String> {
    let mut start = start.trim().to_string();
    let mut end = end.trim().to_string();
    let timezone = timezone.trim().to_string();
    let days = normalize_days(days)?;

    if !start.is_empty() {
        let s = parse_clock(&start)
            .ok_or_else(|| format!("invalid schedule start \"{start}\": expected HH:MM"))?;
        start = format_clock(s);
    }
    if !end.is_empty() {
        let e = parse_clock(&end)
            .ok_or_else(|| format!("invalid schedule end \"{end}\": expected HH:MM"))?;
        end = format_clock(e);
    }
    if start.is_empty() != end.is_empty() {
        return Err("schedule start and end must be provided together".into());
    }
    if schedule_enabled && (start.is_empty() || end.is_empty()) {
        return Err("schedule start and end are required when schedule is enabled".into());
    }
    parse_timezone(&timezone)?;
    Ok((start, end, days, timezone))
}

impl ScheduleSpec {
    pub fn parse(
        schedule_enabled: bool,
        start: &str,
        end: &str,
        days: &[i32],
        timezone: &str,
    ) -> Result<Self, String> {
        if !schedule_enabled {
            return Err("schedule is disabled".into());
        }
        if start.trim().is_empty() || end.trim().is_empty() {
            return Err("schedule start and end are required when schedule is enabled".into());
        }
        let s = parse_clock(start)
            .ok_or_else(|| format!("invalid schedule start \"{start}\": expected HH:MM"))?;
        let e = parse_clock(end)
            .ok_or_else(|| format!("invalid schedule end \"{end}\": expected HH:MM"))?;
        let days = normalize_days(days)?;
        let mut day_flags = [false; 7];
        for d in &days {
            day_flags[*d as usize] = true;
        }
        let tz = parse_timezone(timezone)?;
        Ok(Self {
            start: s,
            end: e,
            full_day: s == e,
            days: day_flags,
            all_days: days.is_empty(),
            tz,
        })
    }

    fn day_allowed(&self, weekday: i64) -> bool {
        if self.all_days {
            return true;
        }
        let wd = weekday.rem_euclid(7);
        self.days[wd as usize]
    }

    /// Local time tuple (weekday 0=Sun, minutes of day) for a UTC timestamp in this spec's timezone.
    fn local_parts(&self, ts: DateTime<FixedOffset>) -> (i64, u32) {
        match self.tz {
            Some(tz) => {
                let local = ts.with_timezone(&tz);
                (
                    local.weekday().num_days_from_sunday() as i64,
                    local.hour() * 60 + local.minute(),
                )
            }
            None => {
                let local = ts.with_timezone(&Local);
                (
                    local.weekday().num_days_from_sunday() as i64,
                    local.hour() * 60 + local.minute(),
                )
            }
        }
    }

    pub fn is_open(&self, ts: DateTime<FixedOffset>) -> bool {
        let (weekday, minutes) = self.local_parts(ts);
        if self.full_day {
            return self.day_allowed(weekday);
        }
        if self.start < self.end {
            return self.day_allowed(weekday) && minutes >= self.start && minutes < self.end;
        }
        if minutes >= self.start {
            self.day_allowed(weekday)
        } else if minutes < self.end {
            self.day_allowed((weekday + 6) % 7)
        } else {
            false
        }
    }
}

/// True when `now` falls in the schedule window (or schedule is disabled).
/// Enabled but invalid config is treated as unavailable (fail-closed).
pub fn is_in_schedule_at(
    schedule_enabled: bool,
    start: &str,
    end: &str,
    days: &[i32],
    timezone: &str,
    now: DateTime<FixedOffset>,
) -> bool {
    if !schedule_enabled {
        return true;
    }
    match ScheduleSpec::parse(schedule_enabled, start, end, days, timezone) {
        Ok(spec) => spec.is_open(now),
        Err(_) => false,
    }
}

pub fn is_available_at(
    enabled: bool,
    schedule_enabled: bool,
    start: &str,
    end: &str,
    days: &[i32],
    timezone: &str,
    now: DateTime<FixedOffset>,
) -> bool {
    enabled && is_in_schedule_at(schedule_enabled, start, end, days, timezone, now)
}

/// Next schedule boundary (unix ms) after `now`. Mirrors Go `NextScheduleChangeAt`:
/// iterates candidate day boundaries and returns the first one where open state changes.
pub fn next_schedule_change_at(
    schedule_enabled: bool,
    start: &str,
    end: &str,
    days: &[i32],
    timezone: &str,
    now: DateTime<FixedOffset>,
) -> Option<i64> {
    if !schedule_enabled {
        return None;
    }
    let spec = ScheduleSpec::parse(schedule_enabled, start, end, days, timezone).ok()?;
    let local_now = match spec.tz {
        Some(tz) => now.with_timezone(&tz).naive_local(),
        None => now.with_timezone(&Local).naive_local(),
    };
    let base_date = local_now.date();
    let mut candidates: Vec<DateTime<FixedOffset>> = Vec::with_capacity(20);
    for offset in -1..=8 {
        let day = base_date + Duration::days(offset);
        let weekday = day.weekday().num_days_from_sunday() as i64;
        if !spec.day_allowed(weekday) {
            continue;
        }
        let (start_naive, end_naive) = if spec.full_day {
            (
                day.and_hms_opt(0, 0, 0)?,
                (day + Duration::days(1)).and_hms_opt(0, 0, 0)?,
            )
        } else {
            let start_naive = day.and_hms_opt(spec.start / 60, spec.start % 60, 0)?;
            let end_day = if spec.start < spec.end {
                day
            } else {
                day + Duration::days(1)
            };
            let end_naive = end_day.and_hms_opt(spec.end / 60, spec.end % 60, 0)?;
            (start_naive, end_naive)
        };
        let to_fixed = |naive: chrono::NaiveDateTime| -> Option<DateTime<FixedOffset>> {
            match spec.tz {
                Some(tz) => tz
                    .from_local_datetime(&naive)
                    .earliest()
                    .map(|d| d.fixed_offset()),
                None => Local
                    .from_local_datetime(&naive)
                    .earliest()
                    .map(|d| d.fixed_offset()),
            }
        };
        if let Some(s) = to_fixed(start_naive) {
            candidates.push(s);
        }
        if let Some(e) = to_fixed(end_naive) {
            candidates.push(e);
        }
    }
    candidates.sort();
    for candidate in candidates {
        if candidate <= now {
            continue;
        }
        let before = candidate - Duration::seconds(1);
        if spec.is_open(before) == spec.is_open(candidate) {
            continue;
        }
        return Some(candidate.timestamp_millis());
    }
    None
}

#[cfg(test)]
mod tests {
    use super::*;

    fn ts(y: i32, mo: u32, d: u32, h: u32, mi: u32, offset_h: i32) -> DateTime<FixedOffset> {
        let off = FixedOffset::east_opt(offset_h * 3600).unwrap();
        off.with_ymd_and_hms(y, mo, d, h, mi, 0).unwrap()
    }

    #[test]
    fn normalizes_schedule() {
        let (s, e, d, tz) = normalize_schedule(true, " 9:05 ", "17:00", &[3, 1], "Asia/Shanghai").unwrap();
        assert!(normalize_schedule(true, "09:00", "17:00", &[1, 1], "").is_err(), "duplicate days are rejected like Go");
        assert_eq!(s, "09:05");
        assert_eq!(e, "17:00");
        assert_eq!(d, vec![1, 3]);
        assert_eq!(tz, "Asia/Shanghai");
        assert!(normalize_schedule(true, "", "17:00", &[], "").is_err());
        assert!(normalize_schedule(true, "", "", &[], "").is_err());
        assert!(normalize_schedule(false, "", "", &[7], "").is_err());
        assert!(normalize_schedule(false, "25:00", "01:00", &[], "").is_err());
    }

    #[test]
    fn schedule_window_same_day_and_cross_midnight() {
        let days = vec![];
        // 09:00-17:00 Asia/Shanghai
        assert!(is_in_schedule_at(true, "09:00", "17:00", &days, "Asia/Shanghai", ts(2026, 12, 22, 10, 0, 8)));
        assert!(!is_in_schedule_at(true, "09:00", "17:00", &days, "Asia/Shanghai", ts(2026, 12, 22, 17, 0, 8)));
        assert!(!is_in_schedule_at(true, "09:00", "17:00", &days, "Asia/Shanghai", ts(2026, 12, 22, 8, 59, 8)));
        // cross midnight 22:00-02:00: 01:00 belongs to previous day's window
        assert!(is_in_schedule_at(true, "22:00", "02:00", &days, "Asia/Shanghai", ts(2026, 12, 22, 1, 0, 8)));
        assert!(is_in_schedule_at(true, "22:00", "02:00", &days, "Asia/Shanghai", ts(2026, 12, 22, 23, 0, 8)));
        assert!(!is_in_schedule_at(true, "22:00", "02:00", &days, "Asia/Shanghai", ts(2026, 12, 22, 3, 0, 8)));
        // full-day window with day filter
        assert!(is_in_schedule_at(true, "00:00", "00:00", &[], "", ts(2026, 12, 22, 12, 0, 8)));
    }

    #[test]
    fn fail_closed_on_invalid() {
        assert!(!is_in_schedule_at(true, "", "", &[], "", ts(2026, 12, 22, 12, 0, 8)));
        assert!(is_in_schedule_at(false, "", "", &[], "", ts(2026, 12, 22, 12, 0, 8)));
    }

    #[test]
    fn next_change_time() {
        // 09:00-17:00 Asia/Shanghai, now 10:00 → next change 17:00 same day (UTC+8)
        let next = next_schedule_change_at(
            true,
            "09:00",
            "17:00",
            &[],
            "Asia/Shanghai",
            ts(2026, 12, 22, 10, 0, 8),
        )
        .unwrap();
        let expected = ts(2026, 12, 22, 17, 0, 8).timestamp_millis();
        assert_eq!(next, expected);
        // full day always open → no state changes → None
        assert!(next_schedule_change_at(true, "00:00", "00:00", &[], "", ts(2026, 12, 22, 10, 0, 8)).is_none());
        // disabled → None
        assert!(next_schedule_change_at(false, "09:00", "17:00", &[], "", ts(2026, 12, 22, 10, 0, 8)).is_none());
    }
}
