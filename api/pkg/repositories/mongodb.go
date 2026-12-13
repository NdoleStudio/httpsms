package repositories

import (
	"context"
	"net/url"
	"reflect"
	"time"

	"github.com/NdoleStudio/stacktrace"
	"github.com/google/uuid"
	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
	"go.opentelemetry.io/contrib/instrumentation/go.mongodb.org/mongo-driver/v2/mongo/otelmongo"
)

const (
	collectionHeartbeats        = "heartbeats"
	collectionHeartbeatMonitors = "heartbeat_monitors"
	collectionContacts          = "contacts"
)

// uuidEncodeValue encodes uuid.UUID as a BSON string
func uuidEncodeValue(_ bson.EncodeContext, vw bson.ValueWriter, val reflect.Value) error {
	u := val.Interface().(uuid.UUID)
	return vw.WriteString(u.String())
}

// uuidDecodeValue decodes a BSON string into uuid.UUID
func uuidDecodeValue(_ bson.DecodeContext, vr bson.ValueReader, val reflect.Value) error {
	str, err := vr.ReadString()
	if err != nil {
		return err
	}
	parsed, err := uuid.Parse(str)
	if err != nil {
		return err
	}
	val.Set(reflect.ValueOf(parsed))
	return nil
}

// newMongoRegistry creates a BSON registry that encodes uuid.UUID as strings
func newMongoRegistry() *bson.Registry {
	rb := bson.NewRegistry()
	rb.RegisterTypeEncoder(reflect.TypeOf(uuid.UUID{}), bson.ValueEncoderFunc(uuidEncodeValue))
	rb.RegisterTypeDecoder(reflect.TypeOf(uuid.UUID{}), bson.ValueDecoderFunc(uuidDecodeValue))
	return rb
}

// NewMongoDB creates a new *mongo.Database connection to MongoDB Atlas and ensures indexes.
// The database name is derived from the appName query parameter in the URI.
func NewMongoDB(uri string) (*mongo.Database, error) {
	dbName, err := parseMongoDBName(uri)
	if err != nil {
		return nil, stacktrace.Propagatef(err, "cannot parse database name from MongoDB URI")
	}

	pingCtx, pingCancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer pingCancel()

	serverAPI := options.ServerAPI(options.ServerAPIVersion1)
	registry := newMongoRegistry()
	opts := options.Client().
		ApplyURI(uri).
		SetServerAPIOptions(serverAPI).
		SetRegistry(registry).
		SetMonitor(otelmongo.NewMonitor())

	client, err := mongo.Connect(opts)
	if err != nil {
		return nil, stacktrace.Propagatef(err, "cannot connect to MongoDB Atlas")
	}

	if err = client.Ping(pingCtx, nil); err != nil {
		return nil, stacktrace.Propagatef(err, "cannot ping MongoDB Atlas")
	}

	db := client.Database(dbName)

	indexCtx, indexCancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer indexCancel()

	if err = createMongoIndexes(indexCtx, db); err != nil {
		return nil, stacktrace.Propagatef(err, "cannot create MongoDB indexes")
	}

	return db, nil
}

// parseMongoDBName extracts the appName query parameter from the MongoDB URI to use as the database name
func parseMongoDBName(uri string) (string, error) {
	parsed, err := url.Parse(uri)
	if err != nil {
		return "", stacktrace.Propagatef(err, "cannot parse MongoDB URI [%s]", uri)
	}

	appName := parsed.Query().Get("appName")
	if appName == "" {
		return "", stacktrace.NewErrorf("MongoDB URI is missing the 'appName' query parameter which is used as the database name")
	}

	return appName, nil
}

func createMongoIndexes(ctx context.Context, db *mongo.Database) error {
	// Heartbeats indexes
	heartbeatsCol := db.Collection(collectionHeartbeats)

	_, err := heartbeatsCol.Indexes().CreateMany(ctx, []mongo.IndexModel{
		{Keys: bson.D{{Key: "user_id", Value: 1}, {Key: "owner", Value: 1}, {Key: "timestamp", Value: -1}}},
		{
			Keys: bson.D{{Key: "timestamp", Value: 1}},
			Options: options.Index().
				SetName("heartbeats_retention").
				SetExpireAfterSeconds(int32((60 * 24 * time.Hour) / time.Second)),
		},
	})
	if err != nil {
		return stacktrace.Propagatef(err, "cannot create indexes on heartbeats collection")
	}

	// Heartbeat monitors indexes
	monitorsCol := db.Collection(collectionHeartbeatMonitors)
	_, err = monitorsCol.Indexes().CreateOne(ctx, mongo.IndexModel{
		Keys:    bson.D{{Key: "user_id", Value: 1}, {Key: "owner", Value: 1}},
		Options: options.Index().SetName("idx_heartbeat_monitors_user_owner").SetUnique(true),
	})
	if err != nil {
		return stacktrace.Propagatef(err, "cannot create indexes on heartbeat_monitors collection")
	}

	contactsCol := db.Collection(collectionContacts)
	_, err = contactsCol.Indexes().CreateMany(ctx, contactMongoIndexModels())
	if err != nil {
		return stacktrace.Propagatef(err, "cannot create indexes on contacts collection")
	}

	return nil
}

func contactMongoIndexModels() []mongo.IndexModel {
	return []mongo.IndexModel{
		{Keys: bson.D{
			{Key: "user_id", Value: 1},
			{Key: "updated_at", Value: -1},
			{Key: "_id", Value: -1},
		}},
		{Keys: bson.D{
			{Key: "user_id", Value: 1},
			{Key: "name", Value: 1},
			{Key: "_id", Value: 1},
		}},
		{Keys: bson.D{
			{Key: "user_id", Value: 1},
			{Key: "phone_numbers", Value: 1},
			{Key: "updated_at", Value: 1},
			{Key: "_id", Value: 1},
		}},
	}
}
