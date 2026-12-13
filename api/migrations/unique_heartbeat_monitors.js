// Before upgrading an existing heartbeat database, back it up and pause API/worker
// writes until this script finishes. Run with mongosh against the API's appName database.
const monitors = db.getCollection("heartbeat_monitors");
monitors
  .aggregate(
    [
      { $set: { scheduled: { $ne: [{ $ifNull: ["$queue_id", ""] }, ""] } } },
      { $sort: { scheduled: -1, updated_at: -1, _id: 1 } },
      {
        $group: {
          _id: { user_id: "$user_id", owner: "$owner" },
          keep: { $first: "$_id" },
          count: { $sum: 1 },
        },
      },
      { $match: { count: { $gt: 1 } } },
    ],
    { allowDiskUse: true },
  )
  .forEach(({ _id, keep }) =>
    monitors.deleteMany({ ..._id, _id: { $ne: keep } }),
  );

// A distinct name lets the old API still find its non-unique index during rollout.
monitors.createIndex(
  { user_id: 1, owner: 1 },
  { name: "idx_heartbeat_monitors_user_owner", unique: true },
);
